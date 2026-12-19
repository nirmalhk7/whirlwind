package workflow

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"whirlwind/internal/model"
	"whirlwind/internal/provider"
	"whirlwind/internal/store"
	"whirlwind/internal/verification"
)

func pendingCodingPairFixture(t *testing.T, checks ...model.Check) (*Engine, model.ExecutionPlan) {
	t.Helper()
	e, idea := approvedIdeaPlannerFixture(t, checks...)
	return e, pendingCodingPairForIdea(t, e, idea)
}

func pendingCodingPairForIdea(t *testing.T, e *Engine, idea model.Idea) model.ExecutionPlan {
	t.Helper()
	var launches atomic.Int32
	e.Adapter = func(model.Provider) provider.Adapter { return markdownPlannerAdapter(t, &launches) }
	e.intakeApprovedIdeas(context.Background())
	if err := e.Step(context.Background(), model.PlanID("idea:"+idea.ID)); err != nil {
		t.Fatal(err)
	}
	plan, _ := localStoredTask(t, e, model.PlanID("idea:"+idea.ID))
	return plan
}
func approvedCodingPairFixture(t *testing.T, checks ...model.Check) (*Engine, model.ExecutionPlan) {
	t.Helper()
	e, plan := pendingCodingPairFixture(t, checks...)
	return e, approveCodingPair(t, e, plan)
}

func approveCodingPair(t *testing.T, e *Engine, plan model.ExecutionPlan) model.ExecutionPlan {
	t.Helper()
	_, version := localStoredTask(t, e, plan.ID)
	if err := e.ReviewLocalPlan(context.Background(), plan.ID, version, "approve", plan.PlanDocument.Hash, ""); err != nil {
		t.Fatal(err)
	}
	plan, _ = localStoredTask(t, e, plan.ID)
	return plan
}

func TestParityApprovalStartsOnlyCoding(t *testing.T) {
	e, plan := approvedCodingPairFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan provider.Input, 4)
	e.Adapter = func(model.Provider) provider.Adapter {
		return connectionAdapterFunc(func(ctx context.Context, input provider.Input, _ provider.Hooks) (provider.Output, error) {
			started <- input
			<-ctx.Done()
			return provider.Output{}, ctx.Err()
		})
	}
	done := make(chan error, 1)
	go func() { done <- e.Step(ctx, plan.ID) }()
	t.Cleanup(func() { cancel(); <-done })
	select {
	case input := <-started:
		if plan.IdeaID == "" || !strings.Contains(input.Prompt, model.IdeaCRC32(plan.IdeaID)) {
			t.Fatal("coding prompt missing idea CRC32")
		}
		if input.Role != "code" {
			t.Fatalf("first agent after approval = %s, want code", input.Role)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Coding did not start")
	}
	rows, err := e.Store.List(ctx, "sessions")
	requireWorkflowSuccess(t, err)
	var roles []string
	for _, row := range rows {
		attempt, err := store.Decode[model.Attempt](row)
		requireWorkflowSuccess(t, err)
		if attempt.Task == plan.ID && (attempt.Role == "code" || attempt.Role == "review") {
			if attempt.IdeaCRC32 != model.IdeaCRC32(plan.IdeaID) {
				t.Fatal("wrong coding tag")
			}
			roles = append(roles, attempt.Role)
		}
	}
	if len(roles) != 1 || roles[0] != "code" {
		t.Fatalf("durable sessions while Coding is still running = %v, want [code]", roles)
	}
}

func TestParityApprovalWorksWithOneAgentSlot(t *testing.T) {
	e, plan := pendingCodingPairFixture(t)
	ctx := context.Background()
	settings := e.settings(ctx)
	settings.GlobalSlots, settings.ProjectSlots = 1, 1
	r, err := e.Store.Get(ctx, "settings", "global")
	requireWorkflowSuccess(t, err)
	requireWorkflowSuccess(t, e.Store.Put(ctx, "settings", "global", settings, r.Version))
	saved := approveCodingPair(t, e, plan)
	if saved.Stage != "coding" {
		t.Fatalf("stage after approval = %s, want coding", saved.Stage)
	}
}

func TestParityCodingForSeparateApprovedPlansCanOverlap(t *testing.T) {
	e, first := approvedCodingPairFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	settings := e.settings(ctx)
	settings.GlobalSlots, settings.ProjectSlots = 2, 2
	row, _ := e.Store.Get(ctx, "settings", "global")
	if err := e.Store.Put(ctx, "settings", "global", settings, row.Version); err != nil {
		t.Fatal(err)
	}
	source, _ := e.Store.Get(ctx, "ideas", first.IdeaID)
	idea, _ := store.Decode[model.Idea](source)
	idea.ID, idea.Direction, idea.DecisionStatus, idea.PlanID = "second", "simplify", "draft", ""
	if err := e.Store.Put(ctx, "ideas", idea.ID, idea, 0); err != nil {
		t.Fatal(err)
	}
	idea.DecisionStatus = "approved"
	if err := e.Store.Put(ctx, "ideas", idea.ID, idea, 1); err != nil {
		t.Fatal(err)
	}
	var launches atomic.Int32
	e.Adapter = func(model.Provider) provider.Adapter { return markdownPlannerAdapter(t, &launches) }
	e.intakeApprovedIdeas(ctx)
	if err := e.Step(ctx, model.PlanID("idea:second")); err != nil {
		t.Fatal(err)
	}
	second, version := localStoredTask(t, e, model.PlanID("idea:second"))
	if err := e.ReviewLocalPlan(ctx, second.ID, version, "approve", second.PlanDocument.Hash, ""); err != nil {
		t.Fatal(err)
	}
	started := make(chan provider.Input, 4)
	e.Adapter = func(model.Provider) provider.Adapter {
		return connectionAdapterFunc(func(ctx context.Context, in provider.Input, _ provider.Hooks) (provider.Output, error) {
			started <- in
			<-ctx.Done()
			return provider.Output{}, ctx.Err()
		})
	}
	done := make(chan error, 2)
	go func() { done <- e.Step(ctx, first.ID) }()
	go func() { done <- e.Step(ctx, second.ID) }()
	t.Cleanup(func() { cancel(); <-done; <-done })
	roles := map[string]int{}
	for n := 0; n < 2; n++ {
		select {
		case in := <-started:
			roles[in.Role]++
		case <-time.After(5 * time.Second):
			t.Fatalf("Coding for separate plans did not overlap: %v", roles)
		}
	}
	if roles["code"] != 2 {
		t.Fatalf("expected two Coding agents: %v", roles)
	}
	if err := e.Step(ctx, first.ID); !errors.Is(err, store.ErrLeased) {
		t.Fatalf("same plan launched duplicate Coding: %v", err)
	}
}

func TestParityReviewEvaluationIncludesPreparedChecklist(t *testing.T) {
	e, plan := approvedCodingPairFixture(t)
	ctx := context.Background()
	project, err := e.Project(ctx, plan.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.prepareWorkspace(ctx, project, &plan); err != nil {
		t.Fatal(err)
	}
	installNativeParityVerifier(t)
	if err := os.WriteFile(filepath.Join(plan.Worktree, "result.txt"), []byte("reviewed result\n"), 0600); err != nil {
		t.Fatal(err)
	}
	submissionGit(t, plan.Worktree, "add", "result.txt")
	submissionGit(t, plan.Worktree, "commit", "-m", "implement result before review")
	requireWorkflowSuccess(t, e.verify(ctx, project, &plan))
	requireWorkflowSuccess(t, e.requireIntegratedQlty(ctx, project, &plan))
	key := fmt.Sprintf("%s:%d", plan.ID, plan.PlanVersion)
	prepared := reviewerPreparation{PlanID: plan.ID, PlanVersion: plan.PlanVersion, Base: plan.Base, DocumentHash: plan.PlanDocument.ApprovedHash, AttemptID: "preparation-attempt", Checklist: []preparationItem{{RequirementID: "REQ-RESULT", Inspection: "Look for exact result file and independent runner evidence."}}}
	if err := e.Store.Put(ctx, "review_preparations", key, prepared, 0); err != nil {
		t.Fatal(err)
	}
	step := &taskStep{Engine: e, ctx: ctx, project: project, task: plan}
	snapshot, err := step.reviewSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(snapshot.Prompt, "Look for exact result file and independent runner evidence.") {
		t.Fatal("Reviewer evaluation omitted completed preparation")
	}
}

func putPairReportFixture(t *testing.T, e *Engine, plan model.ExecutionPlan, project model.Project, stage string, alter func(*verification.JobReport)) {
	t.Helper()
	ctx := context.Background()
	commit := strings.TrimSpace(runFixtureCommand(t, ctx, plan.Worktree, "git", "rev-parse", "HEAD"))
	tree := strings.TrimSpace(runFixtureCommand(t, ctx, plan.Worktree, "git", "rev-parse", "HEAD^{tree}"))
	manifest := verification.JobManifest{Version: 1, JobID: plan.VerificationID, PlanID: plan.ID, PlanVersion: plan.PlanVersion, PlanHash: plan.PlanDocument.ApprovedHash, ConfigurationHash: verificationConfigurationHash(plan), CandidateCommit: commit, CandidateTree: tree, BaseCommit: plan.Base, Commands: []verification.JobCommand{{Name: "test", Command: []string{"sh", "-c", "test -f result.txt"}, TimeoutSeconds: 600}}}
	zero := 0
	report := verification.JobReport{ManifestHash: manifest.Digest(), PlanID: plan.ID, PlanVersion: plan.PlanVersion, PlanHash: manifest.PlanHash, ConfigurationHash: manifest.ConfigurationHash, CandidateCommit: commit, CandidateTree: tree, Passed: true, Results: []verification.JobResult{{Result: verification.Result{Name: "test", Command: []string{"sh", "-c", "test -f result.txt"}, ExitCode: &zero, Passed: true, Runtime: verification.RuntimeIdentity{CleanupVerified: true}}, Status: "pass", ManifestHash: manifest.Digest(), ConfigurationHash: manifest.ConfigurationHash, CandidateCommit: commit, CandidateTree: tree}}}
	if alter != nil {
		alter(&report)
	}
	if stage == "" {
		stage = "complete"
	}
	value := map[string]any{"stage": stage, "provenance": model.Provenance{Task: plan.ID, PlanVersion: plan.PlanVersion, Head: commit, Base: plan.Base, PolicyHash: project.PolicyHash, VerificationID: plan.VerificationID}, "runner_manifest": manifest, "runner_report": report}
	if err := e.Store.Put(ctx, "verification", plan.VerificationID, value, 0); err != nil {
		t.Fatal(err)
	}
}

func TestParityReviewEvaluationRejectsIncompleteOrMismatchedReport(t *testing.T) {
	for _, test := range []struct {
		name, stage string
		alter       func(*verification.JobReport)
	}{
		{name: "unfinished", stage: "running"},
		{name: "missing command", alter: func(r *verification.JobReport) { r.Results = nil }},
		{name: "different candidate", alter: func(r *verification.JobReport) { r.CandidateCommit = strings.Repeat("a", 40) }},
		{name: "different approval", alter: func(r *verification.JobReport) { r.PlanVersion++ }},
		{name: "different configuration", alter: func(r *verification.JobReport) { r.ConfigurationHash = "other" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			e, plan := approvedCodingPairFixture(t)
			ctx := context.Background()
			project, err := e.Project(ctx, plan.ProjectID)
			if err != nil {
				t.Fatal(err)
			}
			if err := e.prepareWorkspace(ctx, project, &plan); err != nil {
				t.Fatal(err)
			}
			plan.VerificationID = "report-identity-test"
			putPairReportFixture(t, e, plan, project, test.stage, test.alter)
			step := &taskStep{Engine: e, ctx: ctx, project: project, task: plan}
			if _, err := step.reviewSnapshot(); !errors.Is(err, errCodingQlty) {
				t.Fatalf("unverified Qlty tree reached Reviewer: %v", err)
			}
			head := submissionGit(t, plan.Worktree, "rev-parse", "HEAD")
			if err := step.validateReviewRunnerReport(head); err == nil || !strings.Contains(err.Error(), "report") {
				t.Fatalf("invalid complete-report handoff accepted: %v", err)
			}
		})
	}
}
