package control

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

type CommandExecutor interface {
	Execute(context.Context, Request) (any, error)
}

type SupervisorDispatcher struct {
	DB             *sql.DB
	Commands       CommandExecutor
	DispatchHealth func() model.DispatchHealth
}

func (d SupervisorDispatcher) Handle(ctx context.Context, request Request) (Response, error) {
	var result any
	var err error
	switch request.Operation {
	case "inspect.snapshot":
		result, err = d.snapshot(ctx, request)
	case "inspect.records":
		result, err = d.records(ctx, request)
	case "inspect.events":
		result, err = d.events(ctx, request)
	case TaskRecoveryOperation:
		if d.DB == nil {
			err = errors.New(stateDatabaseUnavailable)
		} else if strings.TrimSpace(request.PlanID) == "" {
			err = errors.New("plan_id is required for task recovery inspection")
		} else {
			var id string
			id, err = d.resolveIdeaTag(ctx, request.PlanID)
			if err == nil {
				result, err = store.ReadTaskRecovery(ctx, d.DB, id)
			}
		}
	case DispatchHealthOperation:
		if d.DispatchHealth == nil {
			err = ErrDispatchHealthUnavailable
		} else {
			result = d.DispatchHealth()
		}
	default:
		if !allowedAdapterOperation(request.Operation) {
			return Response{}, fmt.Errorf("unsupported local operation %q", request.Operation)
		}
		if d.Commands == nil {
			return Response{}, errors.New("supervisor command adapter unavailable")
		}
		if d.DB != nil {
			request.IdeaCRC32 = store.LinkedIdeaTag(ctx, d.DB, request.ResourceID, request.PlanID)
		}
		switch request.Operation {
		case "inspect.flight", "inspect.scope", "inspect.evidence", "finalization.inspect":
			if d.DB != nil {
				result, err = d.inspectTagged(ctx, request)
				break
			}
			fallthrough
		default:
			result, err = d.Commands.Execute(ctx, request)
		}
	}
	return Response{RequestID: request.RequestID, Result: result}, err
}

func allowedAdapterOperation(operation string) bool {
	if !allowedOperations[operation] {
		return false
	}
	switch operation {
	case "inspect.plan", "inspect.artifact", "inspect.memory", "inspect.flight", "inspect.evidence", "inspect.scope":
		return true
	default:
		return !strings.HasPrefix(operation, inspectOperationPrefix)
	}
}
