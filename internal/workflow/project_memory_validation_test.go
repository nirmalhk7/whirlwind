package workflow

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"whirlwind/internal/model"
	"whirlwind/internal/provider"
	"whirlwind/internal/store"
)

func TestProjectMemoryCandidateEvidenceCheck(t *testing.T) {
	ctx := t.Context()
	engine, task, _ := testEngine(t)
	project, err := engine.Project(ctx, task.ProjectID)
	requireWorkflowSuccess(t, err)
	project = setTestMemoryPolicy(t, engine, project, true)
	const role, attemptID = "code", "correction-evidence-attempt"
	head := strings.Repeat("1", 40)
	task.PlanVersion, task.Base, task.ReviewedCommit, task.VerificationID = 1, strings.Repeat("2", 40), head, "correction-verification"
	taskRecord, err := engine.Store.Get(ctx, "execution_plans", task.ID)
	requireWorkflowSuccess(t, err)
	requireWorkflowSuccess(t, engine.Store.Put(ctx, "execution_plans", task.ID, task, taskRecord.Version))
	source := model.Attempt{AttemptID: attemptID, ProjectID: project.ID, Role: role, Task: task.ID, PlanVersion: task.PlanVersion,
		Finished: true, FinishedAt: "2026-01-02T00:00:00Z", PolicyHash: project.PolicyHash, ContextCommit: head}
	requireWorkflowSuccess(t, engine.Store.Put(ctx, "sessions", attemptID, source, 0))
	version, err := engine.ProposeProjectLesson(ctx, project.ID, role, attemptID, "Keep the indexing fixture small.", project.PolicyHash, 0)
	requireWorkflowSuccess(t, err)
	if _, err := engine.ValidateProjectLessonEvidence(ctx, project.ID, role, attemptID, version-1); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("validation accepted a stale inspection: %v", err)
	}

	const output = "synthetic verification output must stay private"
	check := func(status, reason string, verificationVersion int) {
		t.Helper()
		next, err := engine.ValidateProjectLessonEvidence(ctx, project.ID, role, attemptID, version)
		requireWorkflowSuccess(t, err)
		if next != version+1 {
			t.Fatalf("validation did not advance candidate snapshot version: %d -> %d", version, next)
		}
		version = next
		view, err := engine.ReadProjectMemory(ctx, project.ID, role)
		requireWorkflowSuccess(t, err)
		candidate := view.lessonCandidate(attemptID)
		if candidate == nil || candidate.State != model.LessonQuarantined || candidate.Validation == nil || len(view.Lessons) != 0 {
			t.Fatalf("validation did not preserve quarantine: %+v", view)
		}
		got := candidate.Validation
		wantVerificationID := ""
		if verificationVersion > 0 {
			wantVerificationID = task.VerificationID
		}
		if got.Status != status || got.Reason != reason || got.VerificationVersion != verificationVersion || got.VerificationID != wantVerificationID {
			t.Fatalf("unexpected evidence check: %+v", got)
		}
		raw, err := json.Marshal(got)
		requireWorkflowSuccess(t, err)
		if strings.Contains(string(raw), output) {
			t.Fatal("check output leaked into the evidence assessment")
		}
	}
	check("unavailable", "verification_missing", 0)

	view, projectRecord, err := engine.projectMemoryView(ctx, project.ID, role)
	requireWorkflowSuccess(t, err)
	reader := lessonEvidenceReader{ctx: ctx, store: engine.Store}
	snapshot, err := reader.assess(project.ID, role, *view.lessonCandidate(attemptID))
	requireWorkflowSuccess(t, err)
	provenance := model.Provenance{Task: task.ID, PlanVersion: task.PlanVersion, Head: head, Base: task.Base,
		PolicyHash: project.PolicyHash, VerificationID: task.VerificationID}
	save := func(expected int, stage string, passed bool) {
		t.Helper()
		value := map[string]any{"stage": stage, "provenance": provenance, "report": map[string]any{"passed": passed, "output": output}, "error": output}
		requireWorkflowSuccess(t, engine.Store.Put(ctx, "verification", task.VerificationID, value, expected))
	}
	provenance.Task = "unrelated-fixture-task"
	save(0, "complete", true)
	view.lessonCandidate(attemptID).Validation = &snapshot
	if _, err := engine.saveProjectMemoryView(ctx, view, projectRecord, role, reader.preconditions...); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("save accepted an assessment made before verification appeared: %v", err)
	}
	check("stale", "verification_identity_mismatch", 0)
	provenance.Task = task.ID
	save(1, "complete", true)
	check("unavailable", "verification_unattributed", 2)
	provenance.AttemptIDs = []string{attemptID}
	save(2, "complete", true)
	check("inconclusive", "no_candidate_evaluation", 3)
	save(3, "failed", false)
	check("inconclusive", "no_candidate_evaluation", 4)
	provenance.Head = strings.Repeat("3", 40)
	save(4, "complete", true)
	check("stale", "verification_revision_mismatch", 5)
	source.ContextCommit = provenance.Head
	requireWorkflowSuccess(t, engine.Store.Put(ctx, "sessions", attemptID, source, 1))
	check("stale", "source_attempt_changed", 0)

	task.Issue.Title = memoryTestIssue
	run := &agentRun{Engine: engine, ctx: ctx, project: project, task: task, input: provider.Input{Role: role}}
	recall, err := run.projectMemoryPrompt()
	requireWorkflowSuccess(t, err)
	if recall.Prompt != "" || len(recall.Decisions) != 0 {
		t.Fatalf("assessed candidate entered recall: %+v", recall)
	}
}
