package workflow

import (
	"context"
	"errors"
	"testing"
	"time"

	"whirlwind/internal/model"
	"whirlwind/internal/provider"
	"whirlwind/internal/store"
)

// A queued approved idea must reach the Planner without a wake or periodic scan.
func TestParityPlannerScansAtStartup(t *testing.T) {
	e, idea := approvedIdeaPlannerFixture(t)
	settingsRecord, err := e.Store.Get(t.Context(), "settings", "global")
	requireWorkflowSuccess(t, err)
	settings := e.settings(t.Context())
	settings.Ideation.Cron = ""
	requireWorkflowSuccess(t, e.Store.Put(t.Context(), "settings", "global", settings, settingsRecord.Version))
	e.wake = nil
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	done := make(chan struct{})
	started := make(chan struct{}, 1)
	e.Adapter = func(model.Provider) provider.Adapter {
		return connectionAdapterFunc(func(ctx context.Context, input provider.Input, _ provider.Hooks) (provider.Output, error) {
			if input.Purpose != "idea_planning" || input.OperationID != idea.RunID {
				return provider.Output{}, errors.New("unexpected provider invocation in startup Planner fixture")
			}
			started <- struct{}{}
			<-ctx.Done()
			return provider.Output{}, ctx.Err()
		})
	}
	// Neither a wake nor a periodic tick can admit this backlog.
	go func() { e.run(ctx, nil); close(done) }()
	defer func() { cancel(); <-done }()

	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("startup did not reach the Planner adapter")
	}
	id := model.PlanID("idea:" + idea.ID)
	record, err := e.Store.Get(ctx, "execution_plans", id)
	if err != nil {
		t.Fatalf("startup did not persist the approved Planner backlog: %v", err)
	}
	plan, err := store.Decode[model.ExecutionPlan](record)
	if err != nil || plan.IdeaID != idea.ID || plan.Stage != "planning" {
		t.Fatalf("unexpected startup Planner state: idea=%q stage=%q error=%q decode=%v", plan.IdeaID, plan.Stage, plan.Error, err)
	}
}

func TestParityPlannerWakeScansCommittedBacklog(t *testing.T) {
	e, idea := approvedIdeaPlannerFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	done := make(chan struct{})
	started := make(chan struct{}, 1)
	record, err := e.Store.Get(ctx, "settings", "global")
	requireWorkflowSuccess(t, err)
	settings := e.settings(ctx)
	settings.Ideation.Cron = ""
	settings.Stopped = true
	requireWorkflowSuccess(t, e.Store.Put(ctx, "settings", "global", settings, record.Version))
	e.Adapter = func(model.Provider) provider.Adapter {
		return connectionAdapterFunc(func(ctx context.Context, input provider.Input, _ provider.Hooks) (provider.Output, error) {
			if input.Purpose != "idea_planning" || input.OperationID != idea.RunID {
				return provider.Output{}, errors.New("unexpected provider invocation in wake Planner fixture")
			}
			started <- struct{}{}
			<-ctx.Done()
			return provider.Output{}, ctx.Err()
		})
	}
	// Disable only the periodic tick so the backlog must be found by Wake.
	go func() { e.run(ctx, nil); close(done) }()
	defer func() { cancel(); <-done }()

	// The loop can receive a role request only after its startup scan.
	// A canceled caller cannot admit any work.
	caller, cancelCaller := context.WithCancel(ctx)
	cancelCaller()
	select {
	case e.rolePops <- rolePop{caller: caller, result: make(chan rolePopResult, 1)}:
	case <-ctx.Done():
		t.Fatal("stopped Planner loop did not finish startup")
	}

	record, err = e.Store.Get(ctx, "settings", "global")
	requireWorkflowSuccess(t, err)
	settings.Stopped = false
	requireWorkflowSuccess(t, e.Store.Put(ctx, "settings", "global", settings, record.Version))
	if _, err := e.Store.Get(ctx, "execution_plans", model.PlanID("idea:"+idea.ID)); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected no Planner backlog intake before Wake, got %v", err)
	}
	e.Wake()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("committed wake hint did not dispatch backlog")
	}
}
