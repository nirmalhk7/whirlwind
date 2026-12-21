package workflow

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

type fixturePilotVerifier struct {
	t            *testing.T
	repo         string
	setupFailure bool
	wrongCase    bool
	wrongTree    bool
	definitions  int
	measured     []pilotRevision
}

func (v *fixturePilotVerifier) Define(_ context.Context, binding pilotBinding, requirements []model.Requirement) (pilotCase, bool) {
	v.definitions++
	if got := submissionGit(v.t, v.repo, "rev-parse", "HEAD"); got != binding.Base || len(requirements) != 1 ||
		requirements[0].ID != "REQ-RESULT" {
		v.t.Fatalf("unexpected frozen fixture: %+v %+v", binding, requirements)
	}
	return pilotCase{ID: "read-result", Requirement: requirements[0], Input: deliveryFixturePath, Expected: "reviewed candidate", ExpectedBase: "pending result"}, true
}

func (v *fixturePilotVerifier) Measure(ctx context.Context, check pilotCase, hash string, revision pilotRevision) (pilotMeasurement, error) {
	v.measured = append(v.measured, revision)
	if v.setupFailure {
		return pilotMeasurement{}, errors.New("fixture unavailable")
	}
	if check.Input != deliveryFixturePath || check.ID != "read-result" || hash != evidenceDigest(check) {
		v.t.Fatalf("unexpected independent case: %+v", check)
	}
	if tree := submissionGit(v.t, v.repo, "rev-parse", revision.Commit+"^{tree}"); tree != revision.Tree {
		v.t.Fatalf("fixture received a mismatched commit/tree: %+v", revision)
	}
	// Read the committed fixture value using a fixed path and an exact revision.
	value, err := submissionGitRun(ctx, v.repo, "show", revision.Commit+":"+deliveryFixturePath)
	if err != nil {
		return pilotMeasurement{}, err
	}
	if v.wrongCase {
		hash = "some-other-check"
	}
	if v.wrongTree {
		revision.Tree = "some-other-tree"
	}
	return pilotMeasurement{CheckHash: hash, Revision: revision, Value: value}, nil
}

func TestCandidatePilotWorkflow(t *testing.T) {
	for _, name := range []string{"disabled", "expected_base_failure", "bug_persists", "infrastructure_failure", "wrong_case", "wrong_tree"} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			v := &fixturePilotVerifier{t: t, setupFailure: name == "infrastructure_failure"}
			engine, task, project, record := acceptedDeliveryFixtureOptions(t, nil, nil, nil, true, func(e *Engine, p model.Project, plan *model.ExecutionPlan) {
				v.repo = p.Path
				if name != "disabled" {
					e.candidatePilot = v
				}
				writePilotFixtureValue(t, p.Path, "pending result")
				plan.Worktree = p.Path
				plan.Base = submissionGit(t, p.Path, "rev-parse", "HEAD")
				requireWorkflowSuccess(t, e.prepareWorkspace(ctx, p, plan))
			})
			v.wrongCase, v.wrongTree = name == "wrong_case", name == "wrong_tree"
			step := &taskStep{Engine: engine, ctx: ctx, task: task, project: project, record: record}
			applyFixturePilotReview(t, step)
			if name == "expected_base_failure" || name == "bug_persists" {
				step = assertPilotRestart(t, step, v, name)
			}
			for range 3 {
				requireWorkflowSuccess(t, step.Engine.Step(ctx, task.ID))
			}
			done, _ := localStoredTask(t, step.Engine, task.ID)
			if done.Stage != "complete" || done.Delivery == nil || done.Delivery.Stage != "complete" ||
				done.Delivery.ReviewedCommit != step.task.ReviewedCommit || done.Delivery.VerificationID != step.task.VerificationID ||
				done.Delivery.ReviewID != step.task.ReviewID || done.PR != "" {
				t.Fatalf("pilot changed local delivery authority: %+v", done.Delivery)
			}
			if name == "disabled" {
				assertNoPilotRecord(t, engine.Store, pilotCheckKind, pilotKey(done))
				assertNoPilotRecord(t, engine.Store, pilotObservationsKind, pilotKey(done))
				return
			}
			assertPilotWorkflowEvidence(t, step.Engine.Store, done, v, name)
		})
	}
}

func applyFixturePilotReview(t *testing.T, step *taskStep) {
	t.Helper()
	review, _, accepted, err := step.LoadAcceptedReviewReport(step.ctx, step.task.ID)
	requireWorkflowSuccess(t, err)
	if !accepted {
		t.Fatal("fixture mandatory evidence was not accepted")
	}
	requireWorkflowSuccess(t, step.applyReview(review))
	if step.task.Stage != "submitting" || step.task.Delivery != nil {
		t.Fatalf("pilot changed review transition: %s %+v", step.task.Stage, step.task.Delivery)
	}
}

func writePilotFixtureValue(t *testing.T, repo, value string) {
	t.Helper()
	tddWrite(t, repo, deliveryFixturePath, value+"\n")
	submissionGit(t, repo, "add", deliveryFixturePath)
	submissionGit(t, repo, "commit", "-m", "set synthetic fixture result")
}

func assertPilotWorkflowEvidence(t *testing.T, database *store.Store, done model.ExecutionPlan, v *fixturePilotVerifier, name string) {
	t.Helper()
	ctx, key := t.Context(), pilotKey(done)
	row, err := database.Get(ctx, pilotCheckKind, key)
	requireWorkflowSuccess(t, err)
	receipt, err := store.Decode[pilotCheckReceipt](row)
	requireWorkflowSuccess(t, err)
	if v.definitions != 1 || len(v.measured) == 0 || v.measured[0].Commit != done.Base || receipt.Base != v.measured[0] {
		t.Fatalf("expected one case defined on exact base: %+v %+v", v, receipt)
	}
	if err := database.Put(ctx, pilotCheckKind, key, receipt, row.Version); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("frozen check was writable: %v", err)
	}
	if name == "infrastructure_failure" {
		if receipt.Result != "infrastructure" || len(v.measured) != 1 {
			t.Fatalf("infrastructure failure established red: %+v", receipt)
		}
		assertNoPilotRecord(t, database, pilotObservationsKind, key)
		return
	}
	if receipt.Result != "expected_failure" {
		t.Fatalf("missing expected base assertion failure: %+v", receipt)
	}
	journal := loadPilotJournal(t, database, key)
	if name == "wrong_case" || name == "wrong_tree" {
		if journal.First != nil || len(journal.Candidates) != 1 || journal.Candidates[0].Result != "binding_mismatch" {
			t.Fatalf("mismatched evidence qualified: %+v", journal)
		}
		return
	}
	final := pilotRevision{Commit: done.Delivery.ReviewedCommit, Tree: done.Delivery.Tree}
	wantResult := "unexpected_value"
	if name == "bug_persists" {
		wantResult = "bug_persists"
	}
	if journal.First == nil || journal.First.Revision != v.measured[1] || len(v.measured) != 3 ||
		len(journal.Candidates) != 2 || journal.Candidates[1].Revision != final ||
		journal.Candidates[1].Result != wantResult || journal.First.Revision.Tree == final.Tree {
		t.Fatalf("new tree inherited evidence or displaced the first candidate: %+v", journal)
	}
}

func assertPilotRestart(t *testing.T, previous *taskStep, v *fixturePilotVerifier, name string) *taskStep {
	t.Helper()
	ctx, task := previous.ctx, previous.task
	journal := loadPilotJournal(t, previous.Store, pilotKey(task))
	if journal.First == nil || journal.First.Revision.Commit != task.ReviewedCommit || journal.First.Verification != task.VerificationID ||
		journal.First.Review != task.ReviewID || journal.First.Measurement == nil {
		t.Fatalf("first observation lacks exact evidence: %+v", journal)
	}

	database, err := store.Open(filepath.Join(previous.Root, "state.db"))
	requireWorkflowSuccess(t, err)
	t.Cleanup(func() { _ = database.Close() })
	engine := New(database, previous.GitHub, previous.Root)
	engine.PlansRoot = previous.PlansRoot
	engine.Adapter, engine.candidatePilot = previous.Adapter, v
	step := &taskStep{Engine: engine, ctx: ctx, task: task, project: previous.project, record: previous.record}
	applyFixturePilotReview(t, step)
	if len(v.measured) != 2 || evidenceDigest(loadPilotJournal(t, database, pilotKey(task))) != evidenceDigest(journal) {
		t.Fatalf("restart changed the first observation or repeated a measurement: %+v", v.measured)
	}

	// Simulate a later accepted review with its own verification evidence.
	// The real delivery path must use that candidate even though its pilot check fails.
	value := "changed result"
	if name == "bug_persists" {
		value = "pending result"
	}
	writePilotFixtureValue(t, task.Worktree, value)
	step.task.ReviewedCommit = submissionGit(t, task.Worktree, "rev-parse", "HEAD")
	step.task.VerificationID, step.task.ReviewID = "verification-2", task.ReviewID+"-later"
	p := acceptedReviewProvenance(step.task, step.project.PolicyHash)
	verification := map[string]any{"stage": "running", "provenance": p}
	requireWorkflowSuccess(t, database.Put(ctx, "verification", step.task.VerificationID, verification, 0))
	fixture := &acceptedReviewFixture{ctx: ctx, engine: engine, task: step.task, project: step.project}
	verification["stage"], verification["report"] = "complete", fixture.completeReport(t)
	requireWorkflowSuccess(t, database.Put(ctx, "verification", step.task.VerificationID, verification, 1))
	row, err := database.Get(ctx, "reviews", task.ReviewID)
	requireWorkflowSuccess(t, err)
	review, err := store.Decode[model.Review](row)
	requireWorkflowSuccess(t, err)
	review.Provenance = &p
	requireWorkflowSuccess(t, database.Put(ctx, "reviews", step.task.ReviewID, review, 0))
	requireWorkflowSuccess(t, database.Put(ctx, "execution_plans", task.ID, step.task, step.record.Version))
	applyFixturePilotReview(t, step)
	return step
}

func loadPilotJournal(t *testing.T, database *store.Store, key string) pilotObservations {
	t.Helper()
	record, err := database.Get(t.Context(), pilotObservationsKind, key)
	requireWorkflowSuccess(t, err)
	journal, err := store.Decode[pilotObservations](record)
	requireWorkflowSuccess(t, err)
	return journal
}

func assertNoPilotRecord(t *testing.T, database *store.Store, kind, key string) {
	t.Helper()
	if _, err := database.Get(t.Context(), kind, key); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unexpected %s record: %v", kind, err)
	}
}
