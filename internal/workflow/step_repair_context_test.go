package workflow

import (
	"context"
	"strings"
	"testing"

	"whirlwind/internal/model"
)

func TestRepairFitsApprovedMarkdownWithoutDuplicatingPlanFields(t *testing.T) {
	e, task, repo := testEngine(t)
	ctx := context.Background()
	project, err := e.Project(ctx, task.ProjectID)
	requireWorkflowSuccess(t, err)
	project.Policy.ContextInputTokens = 32768
	requirement := "The change must preserve operator-visible behavior. " + strings.Repeat("Keep the verified behavior. ", 390)
	markdown := "# Approved plan\n\n" + requirement
	task.Worktree = repo
	task.Base, err = e.base(ctx, project)
	requireWorkflowSuccess(t, err)
	task.PlanDocument = &model.PlanDocument{ApprovedHash: localPlanHash(markdown)}
	task.Plan = &model.PlanSpecification{
		Specification: markdown,
		Requirements:  []model.Requirement{{ID: "R1", Outcome: requirement}},
		Units:         []model.Unit{{ID: "main", AllowedPaths: []string{resultFile}}},
	}
	review := model.Review{Findings: []model.Finding{{ID: "blocker", Message: "Preserve the fallback path. " + strings.Repeat("Inspect the verified behavior. ", 530), Blocking: true}}}
	requireWorkflowSuccess(t, e.Store.Put(ctx, "reviews", task.ID+":1:1", review, 0))
	step := taskStep{Engine: e, ctx: ctx, task: task, project: project}
	if _, err := step.repair(); err != nil {
		t.Fatalf("repair could not run with the complete approved Markdown and review: %v", err)
	}
	if step.task.LastAttemptID == "" {
		t.Fatal("repair never reached Coding")
	}
}
