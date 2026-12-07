package workflow

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

func TestAcceptedReviewQueuesFinalizationWithoutInboxEntry(t *testing.T) {
	e, task, _ := testEngine(t)
	task.ChecksPassed = true
	task.Plan = &model.PlanSpecification{Requirements: []model.Requirement{{ID: "R1"}}}
	review := model.Review{Adherence: &model.Adherence{
		Score: 100, Passed: 1, Total: 1, Accepted: true,
		Results: []model.RequirementResult{{ID: "R1", Status: "pass"}},
	}}
	step := &taskStep{Engine: e, ctx: t.Context(), task: task}
	requireWorkflowSuccess(t, step.applyReview(review))
	if step.task.Stage != "submitting" {
		t.Fatalf("accepted candidate did not reach finalization: stage %q", step.task.Stage)
	}
	for _, change := range step.pending {
		if change.Kind == "inbox" {
			t.Fatalf("automatic handoff created an Inbox entry: %+v", change.Value)
		}
	}
}

func TestUnmetReviewReturnsToCodingWithoutChangingApprovedRequirements(t *testing.T) {
	ctx := context.Background()
	e, task := localPlanFixture(t)
	view, err := e.ReadLocalPlan(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, version := localStoredTask(t, e, task.ID)
	if err := e.ReviewLocalPlan(ctx, task.ID, version, "approve", view.Hash, ""); err != nil {
		t.Fatal(err)
	}
	task, _ = localStoredTask(t, e, task.ID)
	project, err := e.Project(ctx, task.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	frozenRecord, err := e.Store.Get(ctx, "plan_versions", task.ID+":1")
	if err != nil {
		t.Fatal(err)
	}
	frozen, err := store.Decode[model.PlanSpecification](frozenRecord)
	if err != nil {
		t.Fatal(err)
	}
	approvedHash := task.PlanDocument.ApprovedHash
	task.Stage, task.Worktree, task.Base, task.ChecksPassed = "review", project.Path, submissionGit(t, project.Path, "rev-parse", "HEAD"), true
	judgment := model.RequirementResult{ID: "REQ-RESULT", Status: "fail", Explanation: "The result is still missing."}
	review := model.Review{Adherence: &model.Adherence{Score: 0, Passed: 0, Total: 1, Accepted: false, Results: []model.RequirementResult{judgment}}, Findings: []model.Finding{{ID: "missing-result", Message: "Implement the approved result behavior.", Blocking: true}}}
	step := &taskStep{Engine: e, ctx: ctx, project: project, task: task}
	if err := step.applyReview(review); err != nil {
		t.Fatal(err)
	}
	if step.task.Stage != "repair" || step.task.PlanVersion != 1 || step.task.PlanDocument.ApprovedHash != approvedHash || !reflect.DeepEqual(step.task.Plan.Requirements, frozen.Requirements) {
		t.Fatalf("review correction lost approved scope or waited for new approval: %+v", step.task)
	}
	if step.task.Delivery != nil || step.task.Submission != nil || step.task.PR != "" {
		t.Fatalf("unmet review finalized or published a candidate: %+v", step.task)
	}
	for _, pending := range step.pending {
		if notice, ok := pending.Value.(model.Notification); ok && pending.Kind == "inbox" {
			if notice.Role != "review" || notice.TaskID != task.ID || notice.Kind != "Changes requested" ||
				!strings.Contains(notice.Current, review.Findings[0].Message) {
				t.Fatalf("misleading dashboard review feedback: %+v", notice)
			}
			return
		}
	}
	t.Error("review findings were not published to the dashboard Inbox")

}
