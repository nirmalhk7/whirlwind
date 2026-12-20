package workflow

import (
	"errors"
	"testing"

	"whirlwind/internal/model"
)

func TestExplicitPoolCapAcrossPreparationAndReview(t *testing.T) {
	for _, first := range []string{"review", "plan", "ideate"} {
		t.Run(first, func(t *testing.T) {
			e, task, _ := testEngine(t)
			ctx := t.Context()
			project, err := e.Project(ctx, task.ProjectID)
			requireWorkflowSuccess(t, err)
			settings := e.settings(ctx)
			settings.Admission.Pools["shared"] = model.QuotaReserve{MaxAgeSeconds: 60, MaxConcurrent: 1}
			current, err := e.Store.Get(ctx, "settings", "global")
			requireWorkflowSuccess(t, err)
			requireWorkflowSuccess(t, e.Store.Put(ctx, "settings", "global", settings, current.Version))
			owner := &agentRun{Engine: e, ctx: ctx, task: task, project: project}
			owner.input.Role = first
			second := &agentRun{Engine: e, ctx: ctx, task: task, project: project}
			second.input.Role = "review"
			if first == "review" {
				second.input.Role = "plan"
			}
			providerA := model.Provider{ID: "credential-a", QuotaPool: "shared"}
			providerB := model.Provider{ID: "credential-b", QuotaPool: "shared"}
			hold, err := owner.reserveAttempt(providerA, "first")
			requireWorkflowSuccess(t, err)
			if hold.PoolConcurrency != 1 {
				t.Fatalf("missing explicit pool slot: %+v", hold)
			}
			_, err = second.reserveAttempt(providerB, "second")
			var wait *AdmissionWait
			if !errors.As(err, &wait) || wait.Kind != "capacity" || wait.Pool != "shared" {
				t.Fatalf("mixed-role attempt entered a full pool: %v", err)
			}
			if first == "ideate" {
				preflight := &agentAttempt{agentRun: owner, id: "first"}
				requireWorkflowSuccess(t, owner.recordPrelaunchFailure(preflight, providerA, errors.New("fixture launch failed")))
			} else {
				// Finish without token/cost observations; capacity is independent of metering.
				requireWorkflowSuccess(t, e.Store.CompleteUsage(ctx, model.UsageEntry{
					AttemptID: "first", TaskID: task.ID, ProjectID: task.ProjectID, Role: first,
				}, nil))
			}
			_, err = second.reserveAttempt(providerB, "second")
			requireWorkflowSuccess(t, err)
		})
	}
}
