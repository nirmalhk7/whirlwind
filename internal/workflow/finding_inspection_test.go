package workflow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"whirlwind/internal/model"
	"whirlwind/internal/provider"
	"whirlwind/internal/store"
)

func TestFindingInspectionUsesReadOnlyReviewerAndCanCancelRepair(t *testing.T) {
	for _, tt := range []struct{ variant, state, stage string }{
		{"inspection-dismissed", "dismissed", "review"},
		{"inspection-confirmed", "confirmed", "repair"},
		{"inspection-forged", "unavailable", "repair"},
	} {
		t.Run(tt.state, func(t *testing.T) {
			e, pending, project := pendingInspection(t, tt.variant)
			ctx := t.Context()
			if _, _, accepted, err := e.LoadAcceptedReviewReport(ctx, pending.ID); err == nil || accepted {
				t.Fatalf("open inspection did not block delivery acceptance: accepted=%t err=%v", accepted, err)
			}
			requireWorkflowSuccess(t, e.Step(ctx, pending.ID))
			current, _ := localStoredTask(t, e, pending.ID)
			work := current.ReviewInspection
			if current.Stage != tt.stage || work.State != tt.state || current.ReviewedCommit != pending.ReviewedCommit {
				t.Fatalf("unexpected inspection transition: stage %s, %+v", current.Stage, work)
			}
			row, err := e.Store.Get(ctx, "sessions", work.AttemptID)
			requireWorkflowSuccess(t, err)
			attempt, err := store.Decode[model.Attempt](row)
			requireWorkflowSuccess(t, err)
			if attempt.Role != "review" || attempt.Purpose != findingInspectionPurpose || attempt.RequestedSessionID != "" ||
				attempt.PlanVersion != pending.PlanVersion || attempt.Task != pending.ID {
				t.Fatalf("inspection ran outside the approved Reviewer context: %+v", attempt)
			}
			if tt.state == "unavailable" {
				if work.Result != nil {
					t.Fatal("fabricated source line became evidence")
				}
				return
			}
			if work.Result == nil || work.Result.Line != 1 || work.Result.Text != "reviewed candidate" {
				t.Fatalf("missing exact candidate evidence: %+v", work)
			}
			saved, err := e.loadReview(ctx, current)
			requireWorkflowSuccess(t, err)
			if !slices.ContainsFunc(saved.Findings, func(f model.Finding) bool { return f.Blocking && !f.Resolved }) {
				t.Fatal("delegated inspection rewrote the earlier review")
			}
			assertInspectionHandoff(t, e, pending, project, tt.stage)
		})
	}
}

func assertInspectionHandoff(t *testing.T, e *Engine, pending model.ExecutionPlan, project model.Project, stage string) {
	t.Helper()
	step, err := e.prepareStep(t.Context(), pending.ID)
	requireWorkflowSuccess(t, err)
	if stage == "repair" {
		prompt, err := step.reviewRepairPrompt("", "")
		requireWorkflowSuccess(t, err)
		if !strings.Contains(prompt, "Independent inspection of finding") {
			t.Fatal("confirmed finding did not pass its evidence to Coder")
		}
		return
	}
	step.task.VerificationID = "fresh-verification-for-the-same-revision"
	if !strings.Contains(step.findingInspectionEvidence(pending.ReviewedCommit), "reviewed candidate") ||
		step.findingInspectionEvidence(pending.Base) != "" {
		t.Fatal("inspection evidence was not pinned to the original candidate")
	}
	ctx := t.Context()
	_, _, accepted, err := e.LoadAcceptedReviewReport(ctx, pending.ID)
	requireWorkflowSuccess(t, err)
	if accepted || step.task.ReviewID != pending.ReviewID {
		t.Fatal("inspection accepted the earlier blocker")
	}
	_, err = persistFixturePrimaryReview(t, e, step.task)
	requireWorkflowSuccess(t, err)
	current, _ := localStoredTask(t, e, pending.ID)
	_, _, accepted, err = e.LoadAcceptedReviewReport(ctx, pending.ID)
	requireWorkflowSuccess(t, err)
	if !accepted || current.Stage != "submitting" || current.ReviewID == pending.ReviewID ||
		current.ReviewedCommit != pending.ReviewedCommit || submissionGit(t, project.Path, "status", "--porcelain") != "" {
		t.Fatalf("fresh review accepted=%t stage=%s review=%s candidate=%s", accepted, current.Stage, current.ReviewID, current.ReviewedCommit)
	}
}

func TestFindingInspectionScopeOnSharedCheckout(t *testing.T) {
	e, task, project := pendingInspection(t, "inspection-dismissed")
	ctx := t.Context()
	task.SharedWorktree = true
	_, version := localStoredTask(t, e, task.ID)
	requireWorkflowSuccess(t, e.Store.Put(ctx, "execution_plans", task.ID, task, version))
	called := false
	e.Adapter = func(model.Provider) provider.Adapter {
		return connectionAdapterFunc(func(_ context.Context, in provider.Input, hooks provider.Hooks) (provider.Output, error) {
			called = true
			if in.CWD == task.Worktree || !in.ReadOnly || !in.Execution.ReadOnly {
				t.Error("inspection shared the candidate checkout or received a writable profile")
			}
			if hooks.RunCheck != nil || in.MCPBroker != nil || in.Execution.MCPBroker != nil {
				t.Error("inspection received a generic Reviewer broker")
			}
			if slices.Contains(in.Execution.ReadRoots, project.Path) || strings.Contains(in.Prompt, deliveryFixturePath) ||
				strings.Contains(in.Prompt, "Versioned handoff:") {
				t.Error("inspection received unrelated checkout access or context")
			}
			files, err := os.ReadDir(in.CWD)
			if err != nil || len(files) != 1 || files[0].IsDir() {
				t.Errorf("inspection view should contain only one file: %v, %v", files, err)
				return provider.Output{}, errors.New("inspection view is expanded")
			}
			data, err := os.ReadFile(filepath.Join(in.CWD, files[0].Name()))
			if err != nil || string(data) != "reviewed candidate\n" {
				t.Errorf("inspection view lacks the pinned file: %q, %v", data, err)
			}
			return provider.Output{Text: `{"disposition":"dismissed","line":1,"text":"reviewed candidate","summary":"Compared the pinned line."}`}, nil
		})
	}
	requireWorkflowSuccess(t, e.Step(ctx, task.ID))
	if after, _ := localStoredTask(t, e, task.ID); !called || after.ReviewInspection.State != "dismissed" {
		t.Fatalf("the scoped inspection did not complete: called=%t inspection=%+v", called, after.ReviewInspection)
	}
}

func TestFindingInspectionDiscardsConfiguredReadRoots(t *testing.T) {
	checkout, candidate, view := t.TempDir(), t.TempDir(), t.TempDir()
	otherRepository := t.TempDir()
	submissionGit(t, otherRepository, "init")
	t.Setenv("GIT_DIR", filepath.Join(otherRepository, ".git"))
	run := agentRun{
		project: model.Project{Path: checkout},
		task:    model.ExecutionPlan{Worktree: candidate},
		input:   provider.Input{CWD: view, Purpose: findingInspectionPurpose, ReadOnly: true},
	}
	profile, err := run.scopedExecutionProfile(&model.SandboxPolicy{ReadRoots: []string{checkout, candidate}}, nil)
	requireWorkflowSuccess(t, err)
	if !profile.ReadOnly || len(profile.ReadRoots) != 0 {
		t.Fatalf("inspection inherited the configured checkout grants: %+v", profile)
	}
	if err := validateInspectionRoots([]string{filepath.Dir(candidate)}, candidate); err == nil {
		t.Fatal("inspection accepted a runtime dependency that contains the candidate")
	}
}

func TestFindingInspectionRejectsAliasedDependencyRoot(t *testing.T) {
	parent := t.TempDir()
	candidate := filepath.Join(parent, "candidate")
	requireWorkflowSuccess(t, os.Mkdir(candidate, 0700))
	alias := filepath.Join(t.TempDir(), "alias")
	requireWorkflowSuccess(t, os.Symlink(parent, alias))
	if err := validateInspectionRoots([]string{alias}, candidate); err == nil {
		t.Fatal("inspection accepted an aliased dependency containing the candidate")
	}
}

func TestFindingInspectionScopesProviderRuntimeDependency(t *testing.T) {
	t.Setenv("WHIRLWIND_EXECUTION_LAUNCHER", "")
	checkout, candidate, view := t.TempDir(), t.TempDir(), t.TempDir()
	dependency := filepath.Join(t.TempDir(), "dependency.txt")
	excluded := filepath.Join(candidate, "candidate.txt")
	for _, file := range []string{dependency, excluded} {
		requireWorkflowSuccess(t, os.WriteFile(file, []byte("fixture"), 0600))
	}
	run := agentRun{
		project: model.Project{Path: checkout},
		task:    model.ExecutionPlan{Worktree: candidate},
		input:   provider.Input{CWD: view, Purpose: findingInspectionPurpose, ReadOnly: true},
	}
	profile, err := run.scopedExecutionProfile(nil, []string{"git", dependency})
	requireWorkflowSuccess(t, err)
	resolved, err := canonicalPath(dependency)
	requireWorkflowSuccess(t, err)
	if !profile.ReadOnly || !slices.Contains(profile.ReadRoots, resolved) {
		t.Fatalf("inspection lost the allowed runtime dependency: %+v", profile)
	}
	if _, err := run.scopedExecutionProfile(nil, []string{"git", excluded}); err == nil {
		t.Fatal("inspection accepted a runtime dependency inside the candidate")
	}
}

func TestFindingInspectionDismissalRequiresExplicitPrimaryResolution(t *testing.T) {
	for _, variant := range []string{"inspection-dismissed", "inspection-omitted", "inspection-downgraded"} {
		t.Run(variant, func(t *testing.T) {
			e, pending, _ := pendingInspection(t, variant)
			requireWorkflowSuccess(t, e.Step(t.Context(), pending.ID))
			dismissed, _ := localStoredTask(t, e, pending.ID)
			if dismissed.ReviewInspection.State != "dismissed" {
				t.Fatalf("fixture did not dismiss the conditional repair: %+v", dismissed.ReviewInspection)
			}
			current, err := persistFixturePrimaryReview(t, e, dismissed)
			requireWorkflowSuccess(t, err)
			review, _, accepted, err := e.LoadAcceptedReviewReport(t.Context(), pending.ID)
			requireWorkflowSuccess(t, err)
			wantAccepted := variant == "inspection-dismissed"
			if accepted != wantAccepted || (current.Stage == "submitting") != wantAccepted {
				t.Fatalf("review acceptance=%t stage=%s for %s", accepted, current.Stage, variant)
			}
			if !wantAccepted && !slices.ContainsFunc(review.Findings, func(f model.Finding) bool {
				return f.ID == "result" && f.Blocking && !f.Resolved && f.Message == "Check the approved text."
			}) {
				t.Fatalf("original blocker disappeared: %+v", review.Findings)
			}
		})
	}
}

func TestFindingInspectionClaimOnceAndRestartFallsBack(t *testing.T) {
	e, task, _ := pendingInspection(t, "inspection-dismissed")
	ctx := t.Context()
	first, release, old, err := e.acquireStepLease(ctx, task.ID, task.ProjectID)
	requireWorkflowSuccess(t, err)
	defer release()
	defer e.Store.Release(ctx, "task:"+task.ID, e.owner, old.Fence)
	step, err := e.prepareStep(first, task.ID)
	requireWorkflowSuccess(t, err)
	id := findingInspectionPurpose + ":" + digest([]any{task.ID, task.PlanVersion})
	claimed, err := step.claimFindingInspection(id, task.ReviewInspection.Source)
	requireWorkflowSuccess(t, err)
	if !claimed {
		t.Fatal("first worker did not claim")
	}
	competing := New(e.Store, nil, e.Root)
	competing.PlansRoot = e.PlansRoot
	if err := competing.Step(ctx, task.ID); !errors.Is(err, store.ErrLeased) {
		t.Fatalf("competing worker acquired a live claim: %v", err)
	}
	requireWorkflowSuccess(t, e.Store.Release(ctx, "task:"+task.ID, e.owner, old.Fence))

	requireWorkflowSuccess(t, competing.Step(ctx, task.ID))
	restarted, _ := localStoredTask(t, e, task.ID)
	if restarted.Stage != "repair" || restarted.ReviewInspection.State != "unavailable" || restarted.ReviewInspection.AttemptID != "" {
		t.Fatalf("restart replayed optional inference or lost the original repair: stage=%q inspection=%+v", restarted.Stage, restarted.ReviewInspection)
	}
	step.task.ReviewInspection.State = "dismissed"
	if err := e.Store.Put(first, "execution_plans", task.ID, step.task, step.record.Version); !errors.Is(err, store.ErrLeased) {
		t.Fatalf("old worker published after losing its lease: %v", err)
	}
}

func TestFindingInspectionRejectsStaleCandidate(t *testing.T) {
	e, task, _ := pendingInspection(t, "inspection-dismissed")
	step, err := e.prepareStep(t.Context(), task.ID)
	requireWorkflowSuccess(t, err)
	step.task.ReviewInspection.Source.Head = task.Base
	if err := step.inspectFinding(); !errors.Is(err, errInspectionSource) {
		t.Fatalf("inspection used evidence from a different commit: %v", err)
	}
	step.task.ReviewInspection.Source.Head = task.ReviewedCommit
	step.task.ChecksPassed = false
	if err := step.inspectFinding(); !errors.Is(err, errInspectionSource) {
		t.Fatalf("inspection bypassed candidate verification: %v", err)
	}
}

func TestFindingInspectionRejectsMutationOfReviewerSnapshot(t *testing.T) {
	e, task, _ := pendingInspection(t, "inspection-dismissed")
	e.Adapter = func(model.Provider) provider.Adapter {
		return connectionAdapterFunc(func(_ context.Context, in provider.Input, _ provider.Hooks) (provider.Output, error) {
			// The fixture adapter runs in-process. Force a dirty read-only snapshot
			// to exercise the host integrity check even if enforcement fails.
			path := filepath.Join(in.CWD, inspectionFileName)
			if err := os.Remove(path); err != nil {
				t.Errorf("fixture could not replace evidence: %v", err)
				return provider.Output{}, err
			}
			err := os.WriteFile(path, []byte("unexpected write"), 0600)
			return provider.Output{Text: `{"disposition":"dismissed","line":1,"text":"reviewed candidate","summary":"Dismiss."}`}, err
		})
	}
	if err := e.Step(t.Context(), task.ID); err == nil {
		t.Fatal("mutated Reviewer snapshot completed an inspection")
	}
	after, _ := localStoredTask(t, e, task.ID)
	if !after.ReviewInspection.Open() || after.ReviewID != task.ReviewID ||
		submissionGit(t, task.Worktree, "status", "--porcelain") != "" {
		t.Fatal("failed snapshot integrity changed the original candidate or disposition")
	}
}

func TestFindingInspectionProposalRequiresFrozenPathAndRoleOutput(t *testing.T) {
	step := taskStep{
		task: model.ExecutionPlan{
			Stage: "review", ChecksPassed: true, ReviewedCommit: "0000000000000000000000000000000000000001",
			Selection: &model.SelectionAuthorization{CandidateID: "approved", CandidateVersion: 1, SelectedAt: "selected"},
			Plan:      &model.PlanSpecification{Units: []model.Unit{{AllowedPaths: []string{"src/**"}}}},
		},
		project: model.Project{Policy: model.Policy{AllowedPaths: []string{"**"}, BlockedPaths: []string{"src/private/**"}}},
	}
	finding := model.Finding{ID: "result", File: "src/result.txt", Blocking: true}
	review := model.Review{InspectFinding: finding.ID, Findings: []model.Finding{finding}}
	if step.queueFindingInspection(review) {
		t.Fatal("unapproved plan accepted a proposal")
	}
	step.task.PlanDocument = &model.PlanDocument{ApprovedHash: "approved"}
	for _, path := range []string{"../result.txt", "elsewhere/result.txt", "src/private/result.txt"} {
		review.Findings[0].File = path
		if step.queueFindingInspection(review) {
			t.Errorf("proposal approved outside frozen scope: %s", path)
		}
	}
	review.Findings[0] = finding
	if !step.queueFindingInspection(review) || step.queueFindingInspection(review) {
		t.Fatal("exactly one scoped proposal should be admitted per approval")
	}
	if err := validateRoleOutput("review", findingInspectionPurpose, `{"summary":"verified","requirements":[]}`); err == nil {
		t.Fatal("ordinary review output completed an inspection")
	}
}

func pendingInspection(t *testing.T, variant string) (*Engine, model.ExecutionPlan, model.Project) {
	t.Helper()
	e, task, project, record := acceptedDeliveryFixtureOptions(t, nil, nil, nil, true,
		func(_ *Engine, project model.Project, _ *model.ExecutionPlan) {
			tddWrite(t, project.Path, localPlanResultFile, "reviewed candidate\n")
			submissionGit(t, project.Path, "add", localPlanResultFile)
			submissionGit(t, project.Path, "commit", "-m", "Add the approved result file")
		})
	ctx := t.Context()
	settings := e.settings(ctx)
	settings.DiskStopGiB, settings.DiskResumeGiB = 1, 2
	settingsRecord, err := e.Store.Get(ctx, "settings", "global")
	requireWorkflowSuccess(t, err)
	requireWorkflowSuccess(t, e.Store.Put(ctx, "settings", "global", settings, settingsRecord.Version))
	task.Stage = "review"
	task.ReviewPasses = 1
	if variant == "inspection-dismissed" {
		settings = e.settings(ctx)
		settings.GlobalSlots, settings.ProjectSlots = 1, 1
		requireWorkflowSuccess(t, e.Store.Put(ctx, "settings", "global", settings, settingsRecord.Version+1))
	}
	requireWorkflowSuccess(t, e.Store.Put(ctx, "execution_plans", task.ID, task, record.Version))
	e.Adapter = func(model.Provider) provider.Adapter {
		return connectionAdapterFunc(func(_ context.Context, in provider.Input, hooks provider.Hooks) (provider.Output, error) {
			if !in.ReadOnly || in.Role != "review" || in.SessionID != "" || in.CWD == task.Worktree {
				return provider.Output{}, errors.New("inspection did not use a fresh read-only Reviewer snapshot")
			}
			if in.Purpose == "primary" {
				if hooks.RunCheck == nil {
					return provider.Output{}, errors.New("primary Reviewer lost its check broker")
				}
				resolved := strings.Contains(in.Prompt, "Independent inspection of finding")
				finding := model.Finding{ID: "result", File: localPlanResultFile, Message: "Check the approved text.", Blocking: true, Resolved: resolved}
				review := model.Review{Summary: "Reviewed the approved text.", InspectFinding: finding.ID, Findings: []model.Finding{finding},
					AdditionalFiles: []model.AdditionalFileReview{{Path: deliveryFixturePath, Status: "needed", Reason: "Candidate records the approved result."}},
					Requirements: []model.RequirementResult{{ID: "REQ-RESULT", Status: "pass", Code: []string{localPlanResultFile},
						Evidence: []string{"Exact candidate verification passed."}, Explanation: "The output is correct."}}}
				if resolved && variant == "inspection-omitted" {
					review.Findings = nil
				}
				if resolved && variant == "inspection-downgraded" {
					review.Findings[0].Blocking = false
					review.Findings[0].Resolved = false
				}
				return provider.Output{Text: jsonText(review)}, nil
			}
			if in.Purpose != findingInspectionPurpose {
				return provider.Output{}, errors.New("unexpected Reviewer purpose")
			}
			result := model.InspectionResult{Disposition: "dismissed", Line: 1, Text: "reviewed candidate", Summary: "Compared the claimed output to the committed line."}
			switch variant {
			case "inspection-confirmed":
				result.Disposition = "confirmed"
			case "inspection-forged":
				result.Text = "fabricated"
			}
			return provider.Output{Text: jsonText(result)}, nil
		})
	}
	task, err = persistFixturePrimaryReview(t, e, task)
	requireWorkflowSuccess(t, err)
	if task.Stage != "review" || !task.ReviewInspection.Open() {
		t.Fatalf("first pass did not hand off a scoped inspection: %+v", task.ReviewInspection)
	}
	return e, task, project
}

func persistFixturePrimaryReview(t *testing.T, e *Engine, task model.ExecutionPlan) (model.ExecutionPlan, error) {
	t.Helper()
	ctx, release, lease, err := e.acquireStepLease(t.Context(), task.ID, task.ProjectID)
	requireWorkflowSuccess(t, err)
	defer release()
	defer e.Store.Release(t.Context(), "task:"+task.ID, e.owner, lease.Fence)
	step, err := e.prepareStep(ctx, task.ID)
	requireWorkflowSuccess(t, err)
	// The delivery fixture supplies pinned host verification. Run the full
	// review and its ordinary acceptance transition over those seeded records.
	review, commit, err := step.performReview()
	requireWorkflowSuccess(t, err)
	requireWorkflowSuccess(t, step.ensureReadOnly(commit))
	step.task.ReviewedCommit = commit
	requireWorkflowSuccess(t, step.saveReview(review))
	if !step.queueFindingInspection(review) {
		requireWorkflowSuccess(t, step.applyReview(review))
	}
	return step.task, e.Store.Write(ctx, append(step.pending, store.Change{
		Kind: "execution_plans", ID: task.ID, Value: step.task, Expected: step.record.Version,
	}), nil)
}
