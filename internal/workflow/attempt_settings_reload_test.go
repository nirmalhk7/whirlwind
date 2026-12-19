package workflow

import (
	"context"
	"errors"
	"testing"

	"whirlwind/internal/model"
	"whirlwind/internal/provider"
	"whirlwind/internal/store"
)

type attemptSettingsSource struct{ err error }

func (s *attemptSettingsSource) Refresh(context.Context) error { return s.err }
func (s *attemptSettingsSource) Persist(_ context.Context, _ []store.Change, commit func() error) error {
	if s.err != nil {
		return s.err
	}
	return commit()
}

func TestAttemptAdmissionRechecksInvalidSettingsAfterAcquire(t *testing.T) {
	e, task, _ := testEngine(t)
	ctx := t.Context()
	project, err := e.Project(ctx, task.ProjectID)
	requireWorkflowSuccess(t, err)
	settings := e.settings(ctx)
	settings.Admission.Pools["shared"] = model.QuotaReserve{MaxAgeSeconds: 60, MaxConcurrent: 1}
	row, err := e.Store.Get(ctx, "settings", "global")
	requireWorkflowSuccess(t, err)
	requireWorkflowSuccess(t, e.Store.Put(ctx, "settings", "global", settings, row.Version))
	source := &attemptSettingsSource{}
	e.Store.Source = source
	requireWorkflowSuccess(t, e.acquire(ctx, project))
	defer e.release(project.ID)
	run := &agentRun{Engine: e, ctx: ctx, task: task, project: project}
	run.input.Role = "plan"
	p := model.Provider{ID: "fixture", QuotaPool: "shared"}
	_, err = run.reserveAttempt(p, "existing")
	requireWorkflowSuccess(t, err)
	source.err = errors.New("fixture YAML invalid")
	if _, err = run.reserveAttempt(p, "blocked"); !errors.Is(err, source.err) {
		t.Fatalf("new attempt after invalid YAML = %v", err)
	}
	source.err = nil
	var wait *AdmissionWait
	if _, err = run.reserveAttempt(p, "blocked"); !errors.As(err, &wait) || wait.Kind != "capacity" {
		t.Fatalf("restored settings did not preserve occupied capacity: %v", err)
	}
	r, err := e.Store.Get(ctx, "budget_reservations", "existing")
	requireWorkflowSuccess(t, err)
	reservation, err := store.Decode[model.BudgetReservation](r)
	requireWorkflowSuccess(t, err)
	if reservation.Status != "active" {
		t.Fatalf("existing reservation changed: %+v", reservation)
	}
}

func TestActivePreparationQuotaEventSurvivesInvalidSettings(t *testing.T) {
	h := preparationHarness(t, true)
	source := &attemptSettingsSource{}
	h.engine.Store.Source = source
	h.engine.Adapter = func(model.Provider) provider.Adapter {
		return connectionAdapterFunc(func(ctx context.Context, in provider.Input, hooks provider.Hooks) (provider.Output, error) {
			source.err = errors.New("fixture YAML invalid")
			defer func() { source.err = nil }()
			hooks.Event("whirlwind/quota", map[string]any{"rateLimits": map[string]any{"primary": map[string]any{"usedPercent": 25.0}}})
			return provider.Output{Text: "completed"}, ctx.Err()
		})
	}
	_, err := h.engine.agent(t.Context(), h.project, h.task, provider.Input{Role: "ideate", CWD: h.cwd, Prompt: "prepare", ReadOnly: true})
	requireWorkflowSuccess(t, err)
}
