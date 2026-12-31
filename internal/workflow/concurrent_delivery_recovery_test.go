package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"whirlwind/internal/model"
	"whirlwind/internal/provider"
	"whirlwind/internal/store"
)

const draftPlanA = "plan A draft\n"

// Verification results are seeded to keep this fixture portable. Review,
// correction, SQLite restart, and local Git delivery use workflow code.
func TestConcurrentApprovedPlansIsolateCorrectionAndReconcileAfterRestart(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	engine, template, project := concurrentDeliveryEngine(t)
	first := approveDeliveryPlan(t, engine, project, template, "plan-a", concurrentPlanAFile, concurrentPlanBFile)
	second := approveDeliveryPlan(t, engine, project, template, "plan-b", concurrentPlanBFile, concurrentPlanAFile)

	buildConcurrentCandidate(t, ctx, engine, project, &first)
	buildConcurrentCandidate(t, ctx, engine, project, &second)
	rejected := reviewConcurrentCandidate(t, ctx, engine, first.ID, "repair")
	if !rejected.ChecksPassed || rejected.ReviewID == "" || rejected.Delivery != nil {
		t.Fatalf("expected verified candidate to require a review correction: %+v", rejected)
	}
	_, firstVersion := localStoredTask(t, engine, first.ID)
	requireWorkflowSuccess(t, engine.SetPlanPaused(ctx, first.ID, firstVersion, true))
	paused, pausedVersion := localStoredTask(t, engine, first.ID)
	if paused.Stage != "paused" || paused.ResumeStage != "repair" {
		t.Fatalf("unexpected checkpoint before restart: %+v", paused)
	}
	mainBefore := submissionGit(t, project.Path, gitRevParseCommand, "refs/heads/main")
	second = reviewConcurrentCandidate(t, ctx, engine, second.ID, "submitting")
	assertPortableReviewAccepted(t, ctx, engine, second)
	requireWorkflowSuccess(t, engine.Step(ctx, second.ID))
	prepared, _ := localStoredTask(t, engine, second.ID)
	if prepared.Delivery == nil || prepared.Delivery.Stage != "prepared" {
		t.Fatalf("peer did not advance while first was paused: %+v", prepared.Delivery)
	}
	// Simulate loss between the Git ref write and the recorded checkpoint:
	// the owned branch exists, but the finalizer worktree does not.
	ref := "refs/heads/" + prepared.Delivery.Branch
	submissionGit(t, project.Path, "update-ref", ref, prepared.ReviewedCommit)
	if _, err := os.Stat(prepared.Delivery.Worktree); !os.IsNotExist(err) {
		t.Fatalf("restart precondition: delivery worktree already exists or cannot be checked: %v", err)
	}
	previousOwner := engine.Owner()
	engine = reopenPortableDeliveryEngine(t, ctx, engine)
	assertPortableReviewAccepted(t, ctx, engine, second)
	if engine.Owner() == previousOwner {
		t.Fatal("fixture did not replace the supervisor owner")
	}
	peerDelivery := assertCompletedPortableDelivery(t, ctx, engine, second)
	_, peerVersion := localStoredTask(t, engine, second.ID)
	paused, version := localStoredTask(t, engine, first.ID)
	if version != pausedVersion || paused.Stage != "paused" || paused.Delivery != nil || paused.ReviewID != rejected.ReviewID {
		t.Fatalf("peer finalization altered the paused record: version=%d plan=%+v", version, paused)
	}
	requireWorkflowSuccess(t, engine.SetPlanPaused(ctx, first.ID, version, false))
	repairConcurrentCandidate(t, ctx, engine, project, first.ID)
	first = reviewConcurrentCandidate(t, ctx, engine, first.ID, "submitting")
	if first.PlanDocument.ApprovedHash != rejected.PlanDocument.ApprovedHash ||
		first.ReviewedCommit == rejected.ReviewedCommit || first.ReviewID == rejected.ReviewID || first.VerificationID == rejected.VerificationID {
		t.Fatalf("repair must keep approval and produce new candidate evidence: rejected=%+v repaired=%+v", rejected, first)
	}
	assertCrossPlanEvidenceRejected(t, ctx, engine, first, second, project)
	firstDelivery := assertCompletedPortableDelivery(t, ctx, engine, first)
	if _, version := localStoredTask(t, engine, second.ID); version != peerVersion {
		t.Fatal("repair or delivery of the first plan rewrote the completed peer")
	}
	if firstDelivery.Branch == peerDelivery.Branch || firstDelivery.Worktree == peerDelivery.Worktree || firstDelivery.Tree == peerDelivery.Tree {
		t.Fatalf("crossed delivery identities: A=%+v B=%+v", firstDelivery, peerDelivery)
	}
	assertConcurrentDeliveryContents(t, project.Path, firstDelivery, "plan-a-unit", concurrentPlanBFile)
	assertConcurrentDeliveryContents(t, project.Path, peerDelivery, "plan-b-unit", concurrentPlanAFile)
	if got := submissionGit(t, project.Path, gitRevParseCommand, "refs/heads/main"); got != mainBefore {
		t.Fatalf("local delivery modified the source branch: %s != %s", got, mainBefore)
	}
	refs := strings.Fields(submissionGit(t, project.Path, "for-each-ref", "--format=%(refname)", "refs/heads/codex/delivery/"))
	if len(refs) != 2 {
		t.Fatalf("expected exactly two delivery branches after restart, got %v", refs)
	}
	assertOneDeliveryNoticeEach(t, ctx, engine, first.ID, second.ID)
}

func concurrentDeliveryEngine(t *testing.T) (*Engine, model.ExecutionPlan, model.Project) {
	t.Helper()
	engine, task, repo := testEngine(t)
	submissionGit(t, repo, "config", "core.logAllRefUpdates", "true")
	if remotes := submissionGit(t, repo, "remote"); remotes != "" {
		t.Fatalf("delivery fixture has remotes: %s", remotes)
	}
	configureDeliveryFixtureFinalizer(t, engine)
	engine.Adapter = func(model.Provider) provider.Adapter { return concurrentDeliveryAdapter{} }
	project, err := engine.Project(t.Context(), task.ProjectID)
	requireWorkflowSuccess(t, err)
	return engine, task, project
}

func approveDeliveryPlan(t *testing.T, engine *Engine, project model.Project, template model.ExecutionPlan, id, own, peer string) model.ExecutionPlan {
	t.Helper()
	check := model.Check{Name: id + "-isolation", Command: []string{"sh", "-c", "test -f " + own + " && test ! -e " + peer}}
	scanner := model.Check{Name: "quality", Command: []string{"qlty", "check", "--upstream", "HEAD", "--fix", "--no-progress", "--sarif"}, Mode: "autofix", ReportFormat: "sarif"}
	return approveConcurrentPlan(t, engine, project, template, id, id+"-unit", own, check, scanner)
}

func buildConcurrentCandidate(t *testing.T, ctx context.Context, engine *Engine, project model.Project, plan *model.ExecutionPlan) {
	t.Helper()
	requireWorkflowSuccess(t, engine.prepareWorkspace(ctx, project, plan))
	requireWorkflowSuccess(t, engine.runUnits(ctx, project, plan, []int{0}))
	requireWorkflowSuccess(t, engine.integrateUnits(ctx, project, plan, []int{0}, map[string]bool{}))
	_, version := localStoredTask(t, engine, plan.ID)
	saveConcurrentVerification(t, ctx, engine, project, plan, version)
}

func repairConcurrentCandidate(t *testing.T, ctx context.Context, engine *Engine, project model.Project, id string) {
	t.Helper()
	plan, version := localStoredTask(t, engine, id)
	if plan.Stage != "repair" {
		t.Fatalf("%s resumed at %s, want repair", id, plan.Stage)
	}
	step := taskStep{Engine: engine, ctx: ctx, project: project, task: plan}
	repairScope, err := step.repairProject()
	requireWorkflowSuccess(t, err)
	priorReview, err := engine.latestReview(ctx, fmt.Sprintf("%s:%d", plan.ID, plan.PlanVersion))
	requireWorkflowSuccess(t, err)
	out, err := engine.agent(ctx, repairScope, plan, provider.Input{Role: "code", CWD: plan.Worktree, Prompt: priorReview})
	requireWorkflowSuccess(t, err)
	requireWorkflowSuccess(t, engine.commit(ctx, repairScope, plan.Worktree, "Address review findings"))
	plan.LastAttemptID = out.AttemptID
	plan.ImplementationAttempts = append(plan.ImplementationAttempts, out.AttemptID)
	saveConcurrentVerification(t, ctx, engine, project, &plan, version)
}

func saveConcurrentVerification(t *testing.T, ctx context.Context, engine *Engine, project model.Project, plan *model.ExecutionPlan, version int) {
	t.Helper()
	plan.Stage, plan.ChecksPassed = "review", true
	plan.VerificationID = store.ID()
	provenance := acceptedReviewProvenance(*plan, project.PolicyHash)
	provenance.Head = submissionGit(t, plan.Worktree, gitRevParseCommand, "HEAD")
	fixture := acceptedReviewFixture{ctx: ctx, engine: engine, project: project, task: *plan}
	evidence := map[string]any{"stage": "running", "provenance": provenance}
	requireWorkflowSuccess(t, engine.Store.Put(ctx, "verification", plan.VerificationID, evidence, 0))
	evidence["stage"], evidence["report"] = "complete", fixture.completeReport(t)
	requireWorkflowSuccess(t, engine.Store.Put(ctx, "verification", plan.VerificationID, evidence, 1))
	requireWorkflowSuccess(t, engine.Store.Put(ctx, "execution_plans", plan.ID, *plan, version))
}

func reviewConcurrentCandidate(t *testing.T, ctx context.Context, engine *Engine, id, wantStage string) model.ExecutionPlan {
	t.Helper()
	plan, _ := localStoredTask(t, engine, id)
	owned, release, lease, err := engine.acquireStepLease(ctx, id, plan.ProjectID)
	requireWorkflowSuccess(t, err)
	defer release()
	defer func() { requireWorkflowSuccess(t, engine.Store.Release(ctx, "task:"+id, engine.Owner(), lease.Fence)) }()
	step, err := engine.prepareStep(owned, id)
	requireWorkflowSuccess(t, err)
	review, commit, err := step.performReview()
	requireWorkflowSuccess(t, err)
	requireWorkflowSuccess(t, step.ensureReadOnly(commit))
	step.task.ReviewedCommit = commit
	requireWorkflowSuccess(t, step.saveReview(review))
	requireWorkflowSuccess(t, step.applyReview(review))
	changes := append(step.pending, store.Change{Kind: "execution_plans", ID: id, Value: step.task, Expected: step.record.Version})
	requireWorkflowSuccess(t, engine.Store.Write(owned, changes, nil))
	plan, _ = localStoredTask(t, engine, id)
	if plan.Stage != wantStage {
		t.Fatalf("%s reached %q, want %q", id, plan.Stage, wantStage)
	}
	return plan
}

func assertConcurrentDeliveryContents(t *testing.T, project string, delivery *model.LocalDelivery, unit, peer string) {
	t.Helper()
	own, want := concurrentPlanFile(unit)
	ref := "refs/heads/" + delivery.Branch
	content, err := exec.CommandContext(t.Context(), "git", "-C", project, "show", ref+":"+own).Output()
	requireWorkflowSuccess(t, err)
	if string(content) != want {
		t.Fatalf("%s delivered %q in %s, want %q", delivery.Branch, content, own, want)
	}
	if _, err := submissionGitRun(t.Context(), project, "cat-file", "-e", ref+":"+peer); err == nil {
		t.Fatalf("%s contains sibling content %s", delivery.Branch, peer)
	}
	if reflog := submissionGit(t, project, "reflog", "show", "--format=%H", ref); reflog != delivery.ReviewedCommit {
		t.Fatalf("expected exactly one ref update for %s, got %q", delivery.Branch, reflog)
	}
}

type concurrentDeliveryAdapter struct{}

func (concurrentDeliveryAdapter) Run(ctx context.Context, input provider.Input, hooks provider.Hooks) (provider.Output, error) {
	switch input.Role {
	case "code":
		return codeConcurrentDelivery(input)
	case "review":
		return reviewConcurrentDelivery(input)
	case "finalizer":
		return (localDeliverySummaryAdapter{}).Run(ctx, input, hooks)
	default:
		return provider.Output{}, fmt.Errorf("unexpected delivery fixture role %q", input.Role)
	}
}

const planADraftFinding = "resolve-plan-a-draft"

func codeConcurrentDelivery(input provider.Input) (provider.Output, error) {
	unit := input.UnitID
	if unit == "" && strings.Contains(input.Prompt, planADraftFinding) {
		unit = "plan-a-unit"
	}
	name, content := concurrentPlanFile(unit)
	switch input.UnitID {
	case "plan-a-unit":
		content = draftPlanA
	case "plan-b-unit":
	case "":
		if unit == "" {
			return provider.Output{}, fmt.Errorf("repair request is missing plan A's finding")
		}
	default:
		return provider.Output{}, fmt.Errorf("unexpected delivery fixture unit %q", unit)
	}
	if err := os.WriteFile(filepath.Join(input.CWD, resultFile), []byte("verified\n"), 0600); err != nil {
		return provider.Output{}, err
	}
	return provider.Output{Text: "Candidate written."}, os.WriteFile(filepath.Join(input.CWD, name), []byte(content), 0600)
}

func reviewConcurrentDelivery(input provider.Input) (provider.Output, error) {
	if !input.ReadOnly || input.Purpose != "primary" {
		return provider.Output{}, fmt.Errorf("expected a read-only primary reviewer")
	}
	id, file := "REQ-PLAN-A", concurrentPlanAFile
	if !strings.Contains(input.Prompt, id) {
		id, file = "REQ-PLAN-B", concurrentPlanBFile
	}
	body, err := os.ReadFile(filepath.Join(input.CWD, file))
	if err != nil {
		return provider.Output{}, err
	}
	result := model.RequirementResult{ID: id, Status: "pass", Code: []string{file}, Evidence: []string{"plan isolation check"}, Explanation: "The reviewed snapshot contains the final plan content."}
	review := model.Review{Summary: result.Explanation, Requirements: []model.RequirementResult{result}}
	if file == concurrentPlanAFile {
		pending := string(body) == draftPlanA
		if pending {
			review.Requirements[0].Status = "fail"
			review.Requirements[0].Explanation = "Plan A still contains draft content."
		}
		review.Findings = []model.Finding{{ID: planADraftFinding, File: file, Message: "Replace plan A's draft with the approved content.", Blocking: true, Resolved: !pending}}
	}
	text, err := json.Marshal(review)
	return provider.Output{Text: string(text)}, err
}

func assertPortableReviewAccepted(t *testing.T, ctx context.Context, engine *Engine, plan model.ExecutionPlan) {
	t.Helper()
	_, evidence, accepted, err := engine.LoadAcceptedReviewReport(ctx, plan.ID)
	if err != nil || !accepted || evidence.Provenance.Head != plan.ReviewedCommit || evidence.Provenance.Task != plan.ID {
		t.Fatalf("plan %s has no matching accepted evidence: %v, %+v", plan.ID, err, evidence)
	}
}

func assertCrossPlanEvidenceRejected(t *testing.T, ctx context.Context, engine *Engine, first, peer model.ExecutionPlan, project model.Project) {
	t.Helper()
	foreign, version := localStoredTask(t, engine, first.ID)
	foreign.ReviewID = peer.ReviewID
	requireWorkflowSuccess(t, engine.Store.Put(ctx, "execution_plans", first.ID, foreign, version))
	_, _, accepted, err := engine.LoadAcceptedReviewReport(ctx, first.ID)
	if accepted || err == nil || !strings.Contains(err.Error(), "review provenance does not match") {
		t.Fatalf("wrong peer review result: accepted=%v err=%v", accepted, err)
	}
	requireWorkflowSuccess(t, engine.Store.Put(ctx, "execution_plans", first.ID, first, version+1))

	// Isolate verification provenance; otherwise an unrelated ReviewID can
	// reject the record before this gate executes.
	foreign = first
	foreign.VerificationID = peer.VerificationID
	_, _, err = engine.loadVerificationEvidence(ctx, foreign, project)
	if err == nil || !strings.Contains(err.Error(), "verification evidence does not match") {
		t.Fatalf("wrong peer verification result: %v", err)
	}
	assertPortableReviewAccepted(t, ctx, engine, first)
}

func reopenPortableDeliveryEngine(t *testing.T, ctx context.Context, prior *Engine) *Engine {
	t.Helper()
	requireWorkflowSuccess(t, prior.Store.Close())
	reopened, err := store.Open(filepath.Join(prior.Root, "state.db"))
	requireWorkflowSuccess(t, err)
	t.Cleanup(func() { _ = reopened.Close() })
	next := New(reopened, prior.GitHub, prior.Root)
	next.codingCheckRunner = prior.codingCheckRunner
	next.PlansRoot, next.Adapter = prior.PlansRoot, prior.Adapter
	requireWorkflowSuccess(t, reopened.RecoverInterrupted(ctx, next.Owner()))
	return next
}

func assertCompletedPortableDelivery(t *testing.T, ctx context.Context, engine *Engine, want model.ExecutionPlan) *model.LocalDelivery {
	t.Helper()
	for range 3 {
		requireWorkflowSuccess(t, engine.Step(ctx, want.ID))
	}
	finished, version := localStoredTask(t, engine, want.ID)
	delivery := finished.Delivery
	if finished.Stage != "complete" || finished.PR != "" || delivery == nil || delivery.Stage != "complete" {
		t.Fatalf("not a completed local delivery: %s %+v", finished.Stage, delivery)
	}
	if delivery.ReviewID != want.ReviewID || delivery.VerificationID != want.VerificationID ||
		delivery.ReviewedCommit != want.ReviewedCommit || delivery.Base != want.Base {
		t.Fatalf("delivery %s has wrong provenance: %+v", want.ID, delivery)
	}
	project, err := engine.Project(ctx, want.ProjectID)
	requireWorkflowSuccess(t, err)
	ref := "refs/heads/" + delivery.Branch
	if got := submissionGit(t, project.Path, gitRevParseCommand, ref); got != want.ReviewedCommit {
		t.Fatalf("delivery branch diverged: %q", got)
	}
	if got := submissionGit(t, project.Path, gitRevParseCommand, ref+"^{tree}"); got != delivery.Tree {
		t.Fatalf("delivery tree diverged: %q != %q", got, delivery.Tree)
	}
	if _, err := os.Stat(delivery.Worktree); !os.IsNotExist(err) {
		t.Fatalf("delivery worktree survived completion: %v", err)
	}
	requireWorkflowSuccess(t, engine.Step(ctx, want.ID))
	if _, after := localStoredTask(t, engine, want.ID); after != version {
		t.Fatal("terminal plan replay rewrote completed delivery")
	}
	return delivery
}

func assertOneDeliveryNoticeEach(t *testing.T, ctx context.Context, engine *Engine, ids ...string) {
	t.Helper()
	inbox, err := engine.Store.List(ctx, "inbox")
	requireWorkflowSuccess(t, err)
	count := map[string]int{}
	for _, record := range inbox {
		notice, err := store.Decode[model.Notification](record)
		requireWorkflowSuccess(t, err)
		if notice.Kind == "delivery" {
			count[notice.TaskID]++
		}
	}
	if len(count) != len(ids) {
		t.Fatalf("unexpected delivery notices: %v", count)
	}
	for _, id := range ids {
		if count[id] != 1 {
			t.Fatalf("expected one durable delivery notice for %s, got %d", id, count[id])
		}
	}
}
