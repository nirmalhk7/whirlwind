package workflow

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"whirlwind/internal/model"
	"whirlwind/internal/provider"
	"whirlwind/internal/store"
)

// A queued approved idea must reach the Planner without a wake or periodic scan.
func TestParityPlannerScansAtStartup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, idea := approvedIdeaPlannerFixture(t)
		settingsRecord, err := e.Store.Get(t.Context(), "settings", "global")
		requireWorkflowSuccess(t, err)
		settings := e.settings(t.Context())
		settings.Ideation.Cron = ""
		requireWorkflowSuccess(t, e.Store.Put(t.Context(), "settings", "global", settings, settingsRecord.Version))
		e.wake = nil
		ctx, cancel := context.WithCancel(context.Background())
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
		go func() { e.Run(ctx); close(done) }()
		defer func() { cancel(); <-done }()

		// Keep the deadline before the two-second tick on the bubble's clock.
		// Git and SQLite work do not consume the deadline while they are running.
		reachedAdapter := false
		select {
		case <-started:
			reachedAdapter = true
		case <-time.After(1500 * time.Millisecond):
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
		if !reachedAdapter {
			t.Fatal("startup did not reach the Planner adapter before the periodic scan")
		}
	})
}

func TestParityPlannerWakeScansCommittedBacklog(t *testing.T) {
	e, _ := approvedIdeaPlannerFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	started := make(chan struct{}, 1)
	r, _ := e.Store.Get(ctx, "settings", "global")
	settings := e.settings(ctx)
	settings.Stopped = true
	if err := e.Store.Put(ctx, "settings", "global", settings, r.Version); err != nil {
		t.Fatal(err)
	}
	e.Adapter = func(model.Provider) provider.Adapter {
		return connectionAdapterFunc(func(ctx context.Context, _ provider.Input, _ provider.Hooks) (provider.Output, error) {
			started <- struct{}{}
			<-ctx.Done()
			return provider.Output{}, ctx.Err()
		})
	}
	go func() { e.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	// Let the stopped startup scan finish before committing eligible work.
	time.Sleep(100 * time.Millisecond)
	r, _ = e.Store.Get(ctx, "settings", "global")
	settings.Stopped = false
	if err := e.Store.Put(ctx, "settings", "global", settings, r.Version); err != nil {
		t.Fatal(err)
	}
	if waker, ok := any(e).(interface{ Wake() }); ok {
		waker.Wake()
	}
	select {
	case <-started:
	case <-time.After(1500 * time.Millisecond):
		t.Fatal("committed wake hint did not dispatch backlog")
	}
}
