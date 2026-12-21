package workflow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"whirlwind/internal/github"
	"whirlwind/internal/model"
	"whirlwind/internal/provider"
	"whirlwind/internal/store"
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
	if !strings.Contains(input.Prompt, "Committed check IDs: [\"test\"]") {
		t.Fatalf("dedicated evidence replay did not name approved check IDs: %s", input.Prompt)
	}
}

func TestDedicatedTDDEvidenceReplayWithoutEvidencePausesBeforeReview(t *testing.T) {
	e, task, repo := testEngine(t)
	ctx := t.Context()
	project, err := e.Project(ctx, task.ProjectID)
	requireWorkflowSuccess(t, err)
	task.Stage, task.Worktree = "repair", repo
	task.Base = submissionGit(t, repo, "rev-parse", "HEAD")
	task.Plan = &model.PlanSpecification{
		Specification: "Approved change requires a test-first regression.",
		Units:         []model.Unit{{ID: "main", AllowedPaths: []string{resultFile}}},
	}
	task.PlanDocument = &model.PlanDocument{ApprovedHash: localPlanHash(task.Plan.Specification)}
	task.Error = errMissingTDDEvidence.Error() + " for result.go; rerun its test-first regression through run_check"
	task.ChecksPassed = false
	record, err := e.Store.Get(ctx, "execution_plans", task.ID)
	requireWorkflowSuccess(t, err)
	requireWorkflowSuccess(t, e.Store.Put(ctx, "execution_plans", task.ID, task, record.Version))
	record, err = e.Store.Get(ctx, "execution_plans", task.ID)
	requireWorkflowSuccess(t, err)
	step := taskStep{Engine: e, ctx: ctx, task: task, project: project, record: record}
	var calls int
	e.Adapter = func(model.Provider) provider.Adapter {
		return connectionAdapterFunc(func(ctx context.Context, input provider.Input, hooks provider.Hooks) (provider.Output, error) {
			calls++
			out, err := (fakeAgent{9}).Run(ctx, input, hooks)
			if err == nil && input.Role == "code" {
				err = os.WriteFile(filepath.Join(input.CWD, "result.go"), []byte("package result\nconst Value = true\n"), 0600)
			}
			return out, err
		})
	}
	finished, err := step.repair()
	if err == nil {
		t.Fatal("dedicated evidence replay advanced without new TDD evidence")
	}
	if !finished {
		t.Fatalf("blocked evidence repair remained in the automatic repair loop: %v", err)
	}
	if reported := step.finishStep(err, nil); !errors.Is(reported, errRepairTDDEvidence) {
		t.Fatalf("direct step must report the blocked replay: %v", reported)
	}
	savedRecord, err := e.Store.Get(ctx, "execution_plans", task.ID)
	requireWorkflowSuccess(t, err)
	saved, err := store.Decode[model.ExecutionPlan](savedRecord)
	requireWorkflowSuccess(t, err)
	if saved.Stage != "paused" || saved.ResumeStage != "repair" || saved.ChecksPassed || saved.ReviewID != "" {
		t.Fatalf("missing TDD evidence did not pause before review: stage=%q resume=%q passed=%v review=%q", saved.Stage, saved.ResumeStage, saved.ChecksPassed, saved.ReviewID)
	}
	if !strings.Contains(saved.Error, "Committed check IDs: [\"test\"]") {
		t.Fatalf("pause error omitted approved check IDs: %s", saved.Error)
	}
	if calls != 1 {
		t.Fatalf("missing evidence triggered an automatic replay loop: coding calls=%d", calls)
	}
	committed, err := github.Run(ctx, repo, "git", "show", "HEAD:result.go")
	requireWorkflowSuccess(t, err)
	if committed != "package result\nconst Value = true" {
		t.Fatalf("blocked candidate commit was not preserved: %q", committed)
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

func TestHostCheckRepairKeepsApprovedScopeWithoutReplayingHistory(t *testing.T) {
	e, task, repo := testEngine(t)
	ctx := t.Context()
	project, err := e.Project(ctx, task.ProjectID)
	requireWorkflowSuccess(t, err)
	task.Stage, task.Worktree = "repair", repo
	task.Base = submissionGit(t, repo, "rev-parse", "HEAD")
	task.Plan = &model.PlanSpecification{
		Objective:     "Preserve the existing fallback",
		Scope:         []string{"Correct only the readiness check"},
		Exclusions:    []string{"Do not change retry policy"},
		Specification: strings.Repeat("Long operator-approved plan prose. ", 500),
		Units:         []model.Unit{{ID: "main", AllowedPaths: []string{"result.go"}}},
	}
	task.HostCheckFailures = 1
	task.Error = "result.go:14: unused result\n" + strings.Repeat("Verbose tool output. ", 500) + "\nrun_check: exit status 1"
	task.Handoff.CompletedWork = []string{strings.Repeat("Old handoff history must not be replayed. ", 120)}
	stop := errors.New("stop after capturing host repair")
	var prompt string
	e.Adapter = func(model.Provider) provider.Adapter {
		return connectionAdapterFunc(func(_ context.Context, in provider.Input, _ provider.Hooks) (provider.Output, error) {
			prompt = in.Prompt
			return provider.Output{}, stop
		})
	}
	step := taskStep{Engine: e, ctx: ctx, task: task, project: project}
	if _, err := step.repair(); !errors.Is(err, stop) {
		t.Fatalf("did not reach Coder with host check failure: %v", err)
	}
	for _, want := range []string{"Preserve the existing fallback", "Correct only the readiness check", "Do not change retry policy", "result.go", "result.go:14: unused result", "run_check: exit status 1"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("host repair omitted %q", want)
		}
	}
	for _, omit := range []string{"Long operator-approved plan prose.", "Old handoff history must not be replayed"} {
		if strings.Contains(prompt, omit) {
			t.Errorf("host repair repeated %q", omit)
		}
	}
	t.Logf("dispatched repair prompt: %d bytes", len(prompt))
	if len(prompt) >= len(task.Error) {
		t.Fatalf("host repair was not bounded: %d bytes for %d bytes of diagnostic", len(prompt), len(task.Error))
	}
}

func TestHostRepairScopeDoesNotIncludeSiblingUnitPaths(t *testing.T) {
	plan := &model.PlanSpecification{Units: []model.Unit{
		{ID: "first", Objective: "Repair the parser", AllowedPaths: []string{"parse.go"}},
		{ID: "second", AllowedPaths: []string{"unrelated.go"}},
	}}
	prompt := qltyRepairPrompt(errors.New("parse.go:14: fixture failure"), plan, "first")
	if !strings.Contains(prompt, "Repair the parser") || strings.Contains(prompt, "unrelated.go") {
		t.Fatalf("unit repair received incorrect scope: %s", prompt)
	}
}
