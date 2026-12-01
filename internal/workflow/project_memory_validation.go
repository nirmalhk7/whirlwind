package workflow

import (
	"context"
	"errors"
	"slices"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

// ValidateProjectLessonEvidence checks attribution against saved supervisor
// records without running a check or assessing the correction's text.
func (e *Engine) ValidateProjectLessonEvidence(ctx context.Context, projectID, role, source string, version int) (int, error) {
	view, project, err := e.projectMemoryView(ctx, projectID, role)
	if err != nil {
		return 0, err
	}
	if !view.Enabled || view.Version != version {
		return 0, store.ErrConflict
	}
	candidate := view.lessonCandidate(source)
	if candidate == nil {
		return 0, store.ErrNotFound
	}
	if candidate.Trigger != model.LessonCorrection || candidate.State != model.LessonQuarantined {
		return 0, store.ErrConflict
	}
	check := lessonEvidenceReader{ctx: ctx, store: e.Store}
	result, err := check.assess(projectID, role, *candidate)
	if err != nil {
		return 0, err
	}
	candidate.Validation = &result
	return e.saveProjectMemoryView(ctx, view, project, role, check.preconditions...)
}

type lessonEvidenceReader struct {
	ctx           context.Context
	store         *store.Store
	preconditions []store.Change
	result        model.LessonEvidenceCheck
}

func (r *lessonEvidenceReader) read(kind, id string) (model.Record, error) {
	record, err := r.store.Get(r.ctx, kind, id)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return model.Record{}, err
	}
	r.preconditions = append(r.preconditions, store.VersionPrecondition(kind, id, record.Version))
	return record, nil
}

func (r *lessonEvidenceReader) outcome(status, reason string) (model.LessonEvidenceCheck, error) {
	r.result.Status, r.result.Reason = status, reason
	return r.result, nil
}

func (r *lessonEvidenceReader) assess(projectID, role string, candidate model.RoleLessonCandidate) (model.LessonEvidenceCheck, error) {
	source, err := r.read("sessions", candidate.AttemptID)
	if err != nil {
		return model.LessonEvidenceCheck{}, err
	}
	if source.Version == 0 {
		return r.outcome("stale", "source_attempt_missing")
	}
	r.result.SourceAttemptVersion = source.Version
	attempt, err := store.Decode[model.Attempt](source)
	if err != nil {
		return model.LessonEvidenceCheck{}, err
	}
	if source.Version != candidate.SourceAttemptVersion || !memorySourceMatches(attempt, candidate.AttemptID, projectID, role) ||
		!completedMemorySource(attempt) || !lessonProvenanceMatches(attempt, candidate.RoleLesson) {
		return r.outcome("stale", "source_attempt_changed")
	}
	if candidate.PlanID == "" || candidate.PlanVersion < 1 {
		return r.outcome("unavailable", "no_task_version")
	}
	taskRecord, err := r.read("execution_plans", candidate.PlanID)
	if err != nil {
		return model.LessonEvidenceCheck{}, err
	}
	if taskRecord.Version == 0 {
		return r.outcome("unavailable", "task_missing")
	}
	task, err := store.Decode[model.ExecutionPlan](taskRecord)
	if err != nil {
		return model.LessonEvidenceCheck{}, err
	}
	if task.ID != candidate.PlanID || task.ProjectID != projectID {
		return r.outcome("stale", "task_identity_mismatch")
	}
	r.result.TaskVersion = taskRecord.Version
	if task.PlanVersion != candidate.PlanVersion {
		return r.outcome("stale", "plan_version_changed")
	}
	if task.VerificationID == "" {
		return r.outcome("unavailable", "no_task_verification")
	}
	return r.assessVerification(task, candidate)
}

func (r *lessonEvidenceReader) assessVerification(task model.ExecutionPlan, candidate model.RoleLessonCandidate) (model.LessonEvidenceCheck, error) {
	record, err := r.read("verification", task.VerificationID)
	if err != nil {
		return model.LessonEvidenceCheck{}, err
	}
	if record.Version == 0 {
		return r.outcome("unavailable", "verification_missing")
	}
	// Read only supervisor provenance and lifecycle metadata. Report contents
	// and diagnostics provide no evidence about the correction's usefulness.
	evidence, err := store.Decode[struct {
		Stage      string           `json:"stage"`
		Provenance model.Provenance `json:"provenance"`
	}](record)
	if err != nil {
		return model.LessonEvidenceCheck{}, err
	}
	p := evidence.Provenance
	if !verificationIdentityMatches(p, task) {
		return r.outcome("stale", "verification_identity_mismatch")
	}
	r.result.VerificationID, r.result.VerificationVersion = record.ID, record.Version
	if p.PolicyHash != candidate.SourcePolicy || task.Base == "" || p.Base != task.Base ||
		p.Head != candidate.SourceCommit || (task.ReviewedCommit != "" && p.Head != task.ReviewedCommit) {
		return r.outcome("stale", "verification_revision_mismatch")
	}
	if evidence.Stage != "complete" && evidence.Stage != "failed" {
		return r.outcome("unavailable", "verification_unfinished")
	}
	if !slices.Contains(p.AttemptIDs, candidate.AttemptID) {
		return r.outcome("unavailable", "verification_unattributed")
	}
	return r.outcome("inconclusive", "no_candidate_evaluation")
}
