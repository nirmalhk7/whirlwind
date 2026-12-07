package workflow

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"whirlwind/internal/model"
	"whirlwind/internal/provider"
	"whirlwind/internal/store"
)

func TestLiveIdeaPlanCorrectionDelivery(t *testing.T) {
	if os.Getenv("WHIRLWIND_TEST_LIVE_CORRECTION_CYCLE") != "1" {
		t.Skip("set WHIRLWIND_TEST_LIVE_CORRECTION_CYCLE=1 to run live agent inference on a disposable project")
	}
	settings := readLiveACPSettings(t)
	t.Setenv("WHIRLWIND_DATA_DIR", t.TempDir())
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Minute)
	defer cancel()
	e, idea := approvedIdeaPlannerFixture(t)
	installNativeParityVerifier(t)
	project, err := e.Project(ctx, idea.ProjectID)
	requireWorkflowSuccess(t, err)
	configureNativeCodingRepository(t, e, &project)
	idea.ID = "live-correction-idea"
	idea.Title = "Print verified output from the result script"
	idea.What = "Make src/result.sh print verified, remove src/obsolete.txt, and add a test-first regression in src/test_result.sh."
	idea.Why = "The script currently prints wrong and has no regression coverage."
	idea.Where = "src/result.sh, src/test_result.sh, src/obsolete.txt"
	idea.HowItHelps = "Makes the script output predictable and regression-tested."
	idea.DecisionStatus = "draft"
	requireWorkflowSuccess(t, e.Store.Put(ctx, "ideas", idea.ID, idea, 0))
	idea.DecisionStatus = "approved"
	requireWorkflowSuccess(t, e.Store.Put(ctx, "ideas", idea.ID, idea, 1))
	installLiveCorrectionAgents(t, e, settings)

	id := model.PlanID("idea:" + idea.ID)
	e.intakeApprovedIdeas(ctx)
	draft := liveCorrectionStep(t, ctx, e, id, "plan_approval")
	view, err := e.ReadLocalPlan(ctx, id)
	requireWorkflowSuccess(t, err)
	before := view.Hash
	spec := *draft.Plan
	spec.Specification = ""
	spec.Scope = append(spec.Scope, "Document the verified output in src/result-notes.md.")
	spec.Where = []string{nativeCodingSource, nativeCodingDelete, nativeCodingTest, nativeCodingNotes}
	spec.Requirements = []model.Requirement{
		{ID: "REQ-RESULT", Outcome: "src/result.sh prints verified, src/obsolete.txt is removed, and src/test_result.sh protects the output.", EvidenceMethod: "Inspect the changed files and run the approved regression check."},
		{ID: "REQ-NOTES", Outcome: "src/result-notes.md tells the reader that the script prints verified.", EvidenceMethod: "Read the note in the candidate tree."},
	}
	spec.AcceptanceCriteria = []string{spec.Requirements[0].Outcome, spec.Requirements[1].Outcome}
	spec.Checks = []model.Check{{Name: nativeCodingCheck}, {Name: "quality"}}
	spec.Units = []model.Unit{{ID: "coding", AllowedPaths: spec.Where, Objective: "Write src/test_result.sh first and use the approved regression check for red and green evidence. Make src/result.sh contain printf verified, remove src/obsolete.txt, and describe the verified output in src/result-notes.md."}}
	_, version := localStoredTask(t, e, id)
	requireWorkflowSuccess(t, e.ReviewLocalPlan(ctx, id, version, "revise", before, "Add a short note documenting the new script output."))
	_, version = localStoredTask(t, e, id)
	requireWorkflowSuccess(t, e.SaveLocalPlan(ctx, id, version, before, RenderPlanDocument(spec)))
	revised, version := localStoredTask(t, e, id)
	if revised.PlanDocument.Hash == before {
		t.Fatal("revision did not change the approved document")
	}
	requireWorkflowSuccess(t, e.ReviewLocalPlan(ctx, id, version, "approve", revised.PlanDocument.Hash, ""))
	t.Logf("Live Planner produced an idea plan. Operator revision changed hash, then exact draft was approved.")

	coded := liveCorrectionStep(t, ctx, e, id, "review")
	assertNativeCodingCandidate(t, e, project, coded)
	if _, err := os.Stat(filepath.Join(coded.Worktree, nativeCodingNotes)); !os.IsNotExist(err) {
		t.Fatalf("first candidate should need the seeded documentation correction: %v", err)
	}
	reviewed := liveCorrectionStep(t, ctx, e, id, "repair")
	record, err := e.Store.Get(ctx, "reviews", reviewed.ReviewID)
	requireWorkflowSuccess(t, err)
	review, err := store.Decode[model.Review](record)
	requireWorkflowSuccess(t, err)
	if !slices.ContainsFunc(review.Findings, func(f model.Finding) bool {
		return f.Blocking && !f.Resolved && strings.Contains(f.Message, "result-notes.md")
	}) {
		t.Fatalf("Reviewer did not report the missing documentation as a blocking finding: %+v", review.Findings)
	}
	repaired := liveCorrectionStep(t, ctx, e, id, "review")
	notes, err := os.ReadFile(filepath.Join(repaired.Worktree, nativeCodingNotes))
	if err != nil || !strings.Contains(string(notes), "verified") {
		t.Fatalf("repair did not implement the Reviewer's finding: %q %v", notes, err)
	}
	accepted := liveCorrectionStep(t, ctx, e, id, "submitting")
	for range 5 {
		current, _ := localStoredTask(t, e, id)
		if current.Stage == "complete" {
			if current.Delivery == nil || current.Delivery.ReviewedCommit != accepted.ReviewedCommit {
				t.Fatalf("Finalizer did not deliver the reviewed commit: %+v", current.Delivery)
			}
			assertLiveCorrectionRoles(t, e, id)
			t.Logf("Finalizer completed local delivery of reviewed commit %s.", accepted.ReviewedCommit)
			return
		}
		requireWorkflowSuccess(t, e.Step(ctx, id))
	}
	t.Fatal("Finalizer did not complete")
}

func installLiveCorrectionAgents(t *testing.T, e *Engine, settings liveACPSettings) {
	t.Helper()
	p, err := liveConfiguredProvider(settings, "codex")
	requireWorkflowSuccess(t, err)
	p, err = liveACPTransport(p, "codex")
	requireWorkflowSuccess(t, err)
	p.Available, p.Quota = true, "unknown"
	requireWorkflowSuccess(t, e.Store.Put(t.Context(), "providers", p.ID, p, 0))
	for _, role := range []string{"plan", "code", "review", "finalizer"} {
		choices := settings.Agents[role]
		if len(choices) == 0 || choices[0].Provider != p.ID {
			t.Fatalf("live correction acceptance requires a configured Codex choice for %s", role)
		}
		putFixtureAgent(t, e.Store, role, model.AgentConfig{Role: role, Chain: choices[:1]})
	}
	e.Adapter = func(selected model.Provider) provider.Adapter {
		adapter := provider.ProcessAdapter{Provider: selected}
		return connectionAdapterFunc(func(ctx context.Context, input provider.Input, hooks provider.Hooks) (provider.Output, error) {
			switch {
			case input.Role == "code" && strings.HasPrefix(input.Prompt, "Implement this approved unit"):
				input.Prompt += "\nDisposable lifecycle fixture: deliberately leave src/result-notes.md for the review-and-repair round. Complete and verify every executable change now. Use check ID regression for test-first red and then green. The test can simply read: test \"$(sh src/result.sh)\" = verified."
			case input.Role == "review" && input.Purpose == "primary":
				input.Prompt += "\nDisposable lifecycle fixture: inspect src/result-notes.md in the candidate. If absent, report one blocking finding with id result-notes and include the exact filename in its message. When the note is present and correct, explicitly resolve that finding. Judge all requirements using the actual candidate."
			}
			return adapter.Run(ctx, input, hooks)
		})
	}
}

func liveCorrectionStep(t *testing.T, ctx context.Context, e *Engine, id, want string) model.ExecutionPlan {
	t.Helper()
	requireWorkflowSuccess(t, e.Step(ctx, id))
	task, _ := localStoredTask(t, e, id)
	if task.Stage != want {
		t.Fatalf("live lifecycle reached %s, want %s, blocker=%q", task.Stage, want, task.Error)
	}
	t.Logf("Live lifecycle reached %s.", want)
	return task
}

func assertLiveCorrectionRoles(t *testing.T, e *Engine, id string) {
	t.Helper()
	rows, err := e.Store.List(t.Context(), "sessions")
	requireWorkflowSuccess(t, err)
	var attempts []model.Attempt
	for _, row := range rows {
		attempt, err := store.Decode[model.Attempt](row)
		requireWorkflowSuccess(t, err)
		if attempt.Task == id && attempt.Provider == "codex" && attempt.Success != nil && *attempt.Success {
			attempts = append(attempts, attempt)
		}
	}
	slices.SortFunc(attempts, func(a, b model.Attempt) int { return strings.Compare(a.StartedAt, b.StartedAt) })
	var roles []string
	for _, attempt := range attempts {
		roles = append(roles, attempt.Role+"/"+attempt.Stage)
	}
	want := []string{"plan/planning", "code/coding", "review/review", "code/repair", "review/review", "finalizer/submitting"}
	index := 0
	for _, item := range roles {
		if index < len(want) && item == want[index] {
			index++
		}
	}
	if index != len(want) {
		t.Fatalf("live role sequence = %v, must include %v in order", roles, want)
	}
	t.Logf("Live role sequence: %v", roles)
}
