package workflow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"whirlwind/internal/model"
	"whirlwind/internal/provider"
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

func TestRepairPromptNamesAllFilesToRestoreForRegressionReplay(t *testing.T) {
	e, task, repo := testEngine(t)
	ctx := t.Context()
	project, err := e.Project(ctx, task.ProjectID)
	requireWorkflowSuccess(t, err)
	task.Stage, task.Worktree = "repair", repo
	task.Base = submissionGit(t, repo, "rev-parse", "HEAD")
	task.Plan = &model.PlanSpecification{Units: []model.Unit{{ID: "main", AllowedPaths: []string{"**"}}}}
	for _, path := range []string{"README.md", "result.sh", "result_test.go"} {
		requireWorkflowSuccess(t, os.WriteFile(filepath.Join(repo, path), []byte("fixture"), 0600))
	}
	submissionGit(t, repo, "add", ".")
	submissionGit(t, repo, "commit", "-m", "Candidate with a source file, a test, and a note")
	stop := errors.New("stop after capturing prompt")
	var prompt string
	e.Adapter = func(model.Provider) provider.Adapter {
		return connectionAdapterFunc(func(_ context.Context, in provider.Input, _ provider.Hooks) (provider.Output, error) {
			prompt = in.Prompt
			return provider.Output{}, stop
		})
	}
	step := taskStep{Engine: e, ctx: ctx, task: task, project: project}
	if _, err := step.repair(); !errors.Is(err, stop) {
		t.Fatalf("did not reach Coder repair: %v", err)
	}
	if !strings.Contains(prompt, `Restore these non-test paths to the pinned base for red: ["README.md","result.sh"]`) {
		t.Fatalf("baseline replay instructions omitted the documentation or included the test: %s", prompt)
	}
}

func TestRepairStaleEvidenceUsesSeparateSessionAndRequiresNewCheck(t *testing.T) {
	e, task, repo := testEngine(t)
	ctx := t.Context()
	project, err := e.Project(ctx, task.ProjectID)
	requireWorkflowSuccess(t, err)
	task.Stage, task.Worktree = "repair", repo
	task.Base = submissionGit(t, repo, "rev-parse", "HEAD")
	task.Plan = &model.PlanSpecification{Units: []model.Unit{{ID: "main", AllowedPaths: []string{"**"}}}}
	task.PlanDocument = &model.PlanDocument{ApprovedHash: localPlanHash(task.Plan.Specification)}
	requireWorkflowSuccess(t, os.WriteFile(filepath.Join(repo, "result.sh"), []byte("printf verified\n"), 0600))
	submissionGit(t, repo, "add", "--", "result.sh")
	submissionGit(t, repo, "commit", "-m", "Approved candidate without current test evidence")
	// A paused task loses its display error on resume. The missing check is still detectable.
	requireWorkflowSuccess(t, pausePlanState(&task))
	requireWorkflowSuccess(t, resumePlanState(&task))
	stop := errors.New("stop after capturing the evidence repair")
	var input provider.Input
	e.Adapter = func(model.Provider) provider.Adapter {
		return connectionAdapterFunc(func(_ context.Context, in provider.Input, _ provider.Hooks) (provider.Output, error) {
			input = in
			return provider.Output{}, stop
		})
	}
	step := taskStep{Engine: e, ctx: ctx, task: task, project: project}
	if _, err := step.repair(); !errors.Is(err, stop) {
		t.Fatalf("did not reach Coder evidence repair: %v", err)
	}
	if input.Purpose != "repair_tdd_evidence" || !strings.Contains(input.Prompt, "record red and green in this attempt") || !strings.Contains(input.Prompt, "restore each from git show HEAD:<path>") {
		t.Fatalf("stale evidence reused the ordinary repair session or its prior results: purpose=%q", input.Purpose)
	}
}

func TestRepairEvidenceRetryStartsFreshEvenAfterPreviousRepair(t *testing.T) {
	e, task, repo := testEngine(t)
	ctx := t.Context()
	chosen := model.Provider{ID: "fake", Kind: "acp"}
	input := provider.Input{Role: "code", CWD: repo, Purpose: "repair_tdd_evidence"}
	previous := storedSession{
		Task: task.ID, Role: input.Role, Provider: chosen.ID, CWD: repo,
		Version: task.PlanVersion, Purpose: input.Purpose, Session: "stale-evidence-session", Transport: "acp",
	}
	requireWorkflowSuccess(t, e.Store.Put(ctx, "sessions", "prior-evidence", previous, 0))
	run := agentRun{Engine: e, ctx: ctx, task: task, input: input}
	requireWorkflowSuccess(t, run.prepareAttemptResume(chosen))
	if run.input.SessionID != "" || run.resumeSource != "" {
		t.Fatalf("reused evidence session %q from attempt %q", run.input.SessionID, run.resumeSource)
	}
}
