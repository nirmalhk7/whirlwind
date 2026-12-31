package workflow

import (
	"context"
	"errors"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

type finalizerAuthorization struct {
	plan   model.Record
	key    string
	guards []store.Change
}

func (a *agentAttempt) finalizerAuthorization(ctx context.Context, record model.Record, plan model.ExecutionPlan) (finalizerAuthorization, error) {
	guards, err := a.patchPublicationGuards(ctx, plan)
	if err == nil {
		err = a.authorizeFinalizerPlan(ctx, record, plan)
	}
	return finalizerAuthorization{plan: record, key: finalizationKey(plan), guards: guards}, err
}

// Snapshot journal versions before authorization and check them again inside
// the SQLite writer transaction, immediately before the Git side effect.
func (a *agentAttempt) patchPublicationGuards(ctx context.Context, plan model.ExecutionPlan) ([]store.Change, error) {
	if plan.Plan == nil || plan.Plan.PatchContract == nil {
		return nil, nil
	}
	if plan.Plan.Approval == nil {
		return nil, errors.New("patch contract approval is missing")
	}
	keys := []model.ConfigurationReference{{Kind: "verification", ID: plan.VerificationID}, {Kind: "reviews", ID: plan.ReviewID}}
	keys = append(keys, plan.Plan.Approval.References...)
	var guards []store.Change
	for _, key := range keys {
		// File-backed references are revalidated by authorizeFinalizerPlan.
		if key.Kind == "quality_files" {
			continue
		}
		record, err := a.Store.Get(ctx, key.Kind, key.ID)
		if err != nil {
			return nil, err
		}
		guards = append(guards, store.VersionPrecondition(key.Kind, key.ID, record.Version))
	}
	return guards, nil
}
