package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"

	"whirlwind/internal/model"
	"whirlwind/internal/provider"
	"whirlwind/internal/store"
)

func TestReviewUsesActiveReviewAfterClockMovesBackwards(t *testing.T) {
	for _, tc := range []struct {
		name     string
		findings []model.Finding
		want     string
	}{
		{"omitted", []model.Finding{}, "repair"},
		{"resolved", []model.Finding{{ID: "blocking", Message: "fixed", Resolved: true}}, "submitting"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			engine, task := localPlanFixture(t)
			view, err := engine.ReadLocalPlan(ctx, task.ID)
			requireWorkflowSuccess(t, err)
			_, version := localStoredTask(t, engine, task.ID)
			requireWorkflowSuccess(t, engine.ReviewLocalPlan(ctx, task.ID, version, "approve", view.Hash, ""))
			task, version = localStoredTask(t, engine, task.ID)
			project, err := engine.Project(ctx, task.ProjectID)
			requireWorkflowSuccess(t, err)
			task.Stage, task.Worktree, task.Base, task.ChecksPassed = "review", project.Path, submissionGit(t, project.Path, "rev-parse", "HEAD"), true
			task.ReviewedCommit, task.VerificationID = task.Base, "fixture-verification"
			proof := model.Provenance{Task: task.ID, PlanVersion: task.PlanVersion, Head: task.Base, Base: task.Base, PolicyHash: project.PolicyHash, VerificationID: task.VerificationID}
			requireWorkflowSuccess(t, engine.Store.Put(ctx, "verification", task.VerificationID, map[string]any{"provenance": proof}, 0))
			task.ReviewID = fmt.Sprintf("%s:%d:2", task.ID, task.PlanVersion)
			task.ReviewPasses = 2
			oldID := fmt.Sprintf("%s:%d:1", task.ID, task.PlanVersion)
			prior := model.Review{Findings: []model.Finding{{ID: "blocking", Message: "still broken", Blocking: true}}, Provenance: &model.Provenance{Task: task.ID, PlanVersion: task.PlanVersion, ReviewID: task.ReviewID}}
			requireWorkflowSuccess(t, engine.Store.Put(ctx, "reviews", oldID, model.Review{}, 0))
			requireWorkflowSuccess(t, engine.Store.Put(ctx, "reviews", task.ReviewID, prior, 0))
			_, err = engine.Store.DB.Exec("UPDATE resources SET updated_at=CASE WHEN id=? THEN 1 ELSE 2 END WHERE kind='reviews' AND id IN (?,?)", task.ReviewID, task.ReviewID, oldID)
			requireWorkflowSuccess(t, err)
			requireWorkflowSuccess(t, engine.Store.Put(ctx, "execution_plans", task.ID, task, version))
			engine.Adapter = func(model.Provider) provider.Adapter {
				return connectionAdapterFunc(func(context.Context, provider.Input, provider.Hooks) (provider.Output, error) {
					b, e := json.Marshal(model.Review{Requirements: []model.RequirementResult{{ID: "REQ-RESULT", Status: "pass", Explanation: "verified", Code: []string{"result.txt"}, Evidence: []string{"fixture check"}}}, Findings: tc.findings, Summary: "review complete"})
					return provider.Output{Text: string(b)}, e
				})
			}
			leaseCtx, release, _, err := engine.acquireStepLease(ctx, task.ID, project.ID)
			requireWorkflowSuccess(t, err)
			defer release()
			step, err := engine.prepareStep(leaseCtx, task.ID)
			requireWorkflowSuccess(t, err)
			review, _, err := step.performReview()
			requireWorkflowSuccess(t, err)
			requireWorkflowSuccess(t, step.saveReview(review))
			requireWorkflowSuccess(t, step.applyReview(review))
			if step.task.Stage != tc.want {
				t.Fatalf("stage=%q want=%q findings=%+v", step.task.Stage, tc.want, review.Findings)
			}
			changes := append(step.pending, store.Change{Kind: "execution_plans", ID: task.ID, Value: step.task, Expected: step.record.Version})
			requireWorkflowSuccess(t, engine.Store.Write(leaseCtx, changes, nil))
			requireWorkflowSuccess(t, engine.Store.Close())
			reopened, err := store.Open(filepath.Join(engine.Root, "state.db"))
			requireWorkflowSuccess(t, err)
			defer reopened.Close()
			record, err := reopened.Get(ctx, "execution_plans", task.ID)
			requireWorkflowSuccess(t, err)
			stored, err := store.Decode[model.ExecutionPlan](record)
			requireWorkflowSuccess(t, err)
			if stored.Stage != tc.want || stored.ReviewID != step.task.ReviewID {
				t.Fatalf("reopened stage=%q review=%q", stored.Stage, stored.ReviewID)
			}
			record, err = reopened.Get(ctx, "reviews", stored.ReviewID)
			requireWorkflowSuccess(t, err)
			storedReview, err := store.Decode[model.Review](record)
			requireWorkflowSuccess(t, err)
			if len(storedReview.Findings) != 1 || storedReview.Findings[0].Resolved != (tc.want == "submitting") {
				t.Fatalf("reopened findings=%+v", storedReview.Findings)
			}
		})
	}
}

func TestPreviousReviewValidatesActivePointerAndPreservesLegacyFallback(t *testing.T) {
	e, task, _ := testEngine(t)
	ctx := context.Background()
	task.PlanVersion = 1
	id := fmt.Sprintf("%s:%d:1", task.ID, task.PlanVersion)
	prior := model.Review{Summary: "legacy"}
	requireWorkflowSuccess(t, e.Store.Put(ctx, "reviews", id, prior, 0))
	step := taskStep{Engine: e, ctx: ctx, task: task}
	value, err := step.previousReview()
	requireWorkflowSuccess(t, err)
	if value == "[]" {
		t.Fatal("legacy latest review was not returned")
	}
	step.task.ReviewID = "foreign:1:1"
	if _, err := step.previousReview(); err == nil {
		t.Fatal("accepted foreign review pointer")
	}
	step.task.ReviewID = fmt.Sprintf("%s:%d:missing", task.ID, task.PlanVersion)
	if _, err := step.previousReview(); err == nil {
		t.Fatal("accepted missing active review")
	}
	step.task.ReviewID = id
	if _, err := step.previousReview(); err == nil {
		t.Fatal("accepted active review without provenance")
	}
}

func TestLegacyReviewReadFailuresStopHandoff(t *testing.T) {
	e, task, _ := testEngine(t)
	task.PlanVersion = 1
	step := taskStep{Engine: e, ctx: t.Context(), task: task}
	id := fmt.Sprintf("%s:%d:1", task.ID, task.PlanVersion)
	requireWorkflowSuccess(t, e.Store.Put(t.Context(), "reviews", id, map[string]string{"findings": "unreadable"}, 0))
	if _, err := step.mergePreviousReview(model.Review{}, reviewSnapshot{}); err == nil {
		t.Error("review ignored unreadable prior findings")
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	step.ctx = cancelled
	if _, err := step.repairFindings(""); err == nil {
		t.Error("repair treated a cancelled history lookup as empty history")
	}
}
