package workflow

import (
	"context"
	"testing"
	"time"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

const (
	onboardingFixtureDay        = "2026-11-24"
	onboardingFixtureWaitingRun = "operation:waiting"
)

func queuedOnboardingIdeation(t *testing.T, e *Engine, project model.Project, id string, input map[string]any) {
	t.Helper()
	requireWorkflowSuccess(t, e.Store.Put(t.Context(), "operations", id, model.Operation{
		Kind: "ideation", Subject: project.ID, Stage: "queued", Input: input,
	}, 0))
}

func inspectOnboardingIdeation(t *testing.T, e *Engine, id string) (model.Operation, int) {
	t.Helper()
	record, err := e.Store.Get(t.Context(), "operations", id)
	requireWorkflowSuccess(t, err)
	op, err := store.Decode[model.Operation](record)
	requireWorkflowSuccess(t, err)
	return op, record.Version
}

func setOnboardingProjectStatus(t *testing.T, e *Engine, project model.Project, status string) {
	t.Helper()
	record, err := e.Store.Get(t.Context(), "projects", project.ID)
	requireWorkflowSuccess(t, err)
	project.Status = status
	requireWorkflowSuccess(t, e.Store.Put(t.Context(), "projects", project.ID, project, record.Version))
}

func TestDisabledCronNeverDispatchesOldIdeationRequests(t *testing.T) {
	f := prepareNoveltyTest(t, nil)
	e, ctx := f.engine, t.Context()
	setOnboardingProjectStatus(t, e, f.project, "approved")
	settings, err := e.Store.Get(ctx, "settings", "global")
	requireWorkflowSuccess(t, err)
	config := e.settings(ctx)
	config.Ideation.Cron = ""
	requireWorkflowSuccess(t, e.Store.Put(ctx, "settings", "global", config, settings.Version))

	for id, input := range map[string]map[string]any{
		"registration": {"trigger": model.RegistrationIdeationTrigger},
		"manual":       {"fresh": true},
	} {
		op := model.Operation{Kind: "ideation", Subject: f.project.ID, Stage: "queued", Input: input}
		requireWorkflowSuccess(t, e.Store.Put(ctx, "operations", id, op, 0))
	}
	e.Daily(ctx)
	e.background.Wait()
	if f.fixture.generations != 0 {
		t.Fatalf("old queued requests reached the agent with cron disabled: %d calls", f.fixture.generations)
	}
	for _, id := range []string{"registration", "manual"} {
		record, err := e.Store.Get(ctx, "operations", id)
		requireWorkflowSuccess(t, err)
		op, err := store.Decode[model.Operation](record)
		requireWorkflowSuccess(t, err)
		if op.Stage != "interrupted" || op.FinishedAt == "" {
			t.Errorf("obsolete queued request still looks runnable: %+v", op)
		}
	}
}

func TestScheduledIdeationWaitsForSetupAtDispatchAndLeasedStart(t *testing.T) {
	f := prepareNoveltyTest(t, nil)
	e, ctx := f.engine, t.Context()
	setOnboardingProjectStatus(t, e, f.project, "draft")
	queuedOnboardingIdeation(t, e, f.project, "waiting", map[string]any{
		"project_id": f.project.ID, "day": onboardingFixtureDay, "trigger": scheduledIdeationTrigger,
	})
	e.dispatchQueuedIdeation(ctx)
	e.background.Wait()
	op, initialVersion := inspectOnboardingIdeation(t, e, "waiting")
	if op.Stage != "queued" || f.fixture.generations != 0 {
		t.Fatalf("draft project ran ideation: %+v", op)
	}
	record, err := e.Store.Get(ctx, "operations", "waiting")
	requireWorkflowSuccess(t, err)
	lease, err := e.Store.Claim(ctx, onboardingFixtureWaitingRun, e.owner, time.Minute)
	requireWorkflowSuccess(t, err)
	stale := f.project
	stale.Status = "approved"
	requireWorkflowSuccess(t, e.runQueuedIdeation(ctx, stale, record, onboardingFixtureWaitingRun, lease.Fence))
	requireWorkflowSuccess(t, e.Store.Release(context.Background(), onboardingFixtureWaitingRun, e.owner, lease.Fence))
	op, version := inspectOnboardingIdeation(t, e, "waiting")
	if version != initialVersion || op.Stage != "queued" || f.fixture.generations != 0 {
		t.Fatalf("worker lease bypassed project setup: %+v", op)
	}
	setOnboardingProjectStatus(t, e, f.project, "approved")
	for range 2 {
		e.dispatchQueuedIdeation(ctx)
		e.background.Wait()
	}
	op, _ = inspectOnboardingIdeation(t, e, "waiting")
	if op.Stage != "complete" || f.fixture.generations != 1 {
		t.Fatalf("ready project did not generate ideas exactly once: %+v", op)
	}
}
