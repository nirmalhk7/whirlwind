package workflow

import (
	"testing"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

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
