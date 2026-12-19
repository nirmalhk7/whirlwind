package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"whirlwind/internal/model"
	"whirlwind/internal/policy"
	"whirlwind/internal/store"
)

const maxRoleLessons = 12
const maxLessonBytes = 400

type ProjectMemoryView struct {
	policyVersion int
	Enabled       bool                        `json:"enabled"`
	Version       int                         `json:"version"`
	PolicyHash    string                      `json:"policy_hash,omitempty"`
	Lessons       []model.RoleLesson          `json:"lessons"`
	Candidates    []model.RoleLessonCandidate `json:"candidates,omitempty"`
}

func memoryRole(role string) bool {
	switch role {
	case "ideate", "plan", "code", "review":
		return true
	}
	return false
}

func (e *Engine) ReadProjectMemory(ctx context.Context, projectID, role string) (ProjectMemoryView, error) {
	view, _, err := e.projectMemoryView(ctx, projectID, role)
	return view, err
}

func (e *Engine) projectMemoryView(ctx context.Context, projectID, role string) (ProjectMemoryView, model.Record, error) {
	view := ProjectMemoryView{Lessons: []model.RoleLesson{}}
	if projectID == "" || !memoryRole(role) {
		return view, model.Record{}, errors.New("memory requires a registered project ID and role ideate, plan, code or review")
	}
	record, err := e.Store.Get(ctx, "projects", projectID)
	if err != nil {
		return view, record, err
	}
	project, err := store.Decode[model.Project](record)
	if err != nil || project.ID != projectID {
		return view, record, store.ErrConflict
	}
	memory, err := e.Store.ProjectRoleMemory(ctx, projectID, role)
	if err != nil {
		return view, record, err
	}
	view.Version = memory.Version
	if project.ManagedPolicy && project.Policy.ProjectMemory {
		rules, revision, err := e.managedProjectPolicy(ctx, project)
		if err == nil && rules.ProjectMemory {
			view.Enabled, view.PolicyHash = true, project.PolicyHash
			view.policyVersion = revision
			if memory.PolicyHash == view.PolicyHash && memory.PolicyVersion == view.policyVersion {
				view.Lessons = memory.Lessons
				view.Candidates = memory.Candidates
			}
		}
	}
	return view, record, nil
}

func (e *Engine) RememberProjectLesson(ctx context.Context, projectID, role, source, note, policyHash string, version int) (int, error) {
	return e.recordProjectLesson(ctx, projectID, role, source, note, policyHash, version, false)
}

func (e *Engine) ProposeProjectLesson(ctx context.Context, projectID, role, source, note, policyHash string, version int) (int, error) {
	return e.recordProjectLesson(ctx, projectID, role, source, note, policyHash, version, true)
}

func (e *Engine) SetProjectLessonCandidateDisabled(ctx context.Context, projectID, role, source string, version int, disable bool) (int, error) {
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
	if candidate.Trigger != model.LessonCorrection {
		return 0, store.ErrConflict
	}
	if disable && candidate.State == model.LessonQuarantined {
		candidate.State = model.LessonDisabled
		return e.saveProjectMemoryView(ctx, view, project, role)
	}
	if disable || candidate.State != model.LessonDisabled {
		return 0, store.ErrConflict
	}

	provenance, err := e.memoryLessonSource(ctx, source, projectID, role)
	if errors.Is(err, store.ErrNotFound) || errors.Is(err, errInvalidMemorySource) {
		return 0, fmt.Errorf("%w: candidate source is no longer available", store.ErrConflict)
	}
	if err != nil {
		return 0, err
	}
	if provenance.version != candidate.SourceAttemptVersion || !lessonProvenanceMatches(provenance.attempt, candidate.RoleLesson) {
		return 0, fmt.Errorf("%w: candidate source changed", store.ErrConflict)
	}
	candidate.State = model.LessonQuarantined
	return e.saveProjectMemoryView(ctx, view, project, role, store.VersionPrecondition("sessions", source, provenance.version))
}

func (view *ProjectMemoryView) lessonCandidate(attemptID string) *model.RoleLessonCandidate {
	for index := range view.Candidates {
		if view.Candidates[index].AttemptID == attemptID {
			return &view.Candidates[index]
		}
	}
	return nil
}

func (e *Engine) recordProjectLesson(ctx context.Context, projectID, role, source, note, policyHash string, version int, quarantine bool) (int, error) {
	note, err := normalizeMemoryNote(note)
	if err != nil {
		return 0, err
	}
	view, project, err := e.projectMemoryView(ctx, projectID, role)
	if err != nil {
		return 0, err
	}
	if !view.Enabled || view.PolicyHash != policyHash || view.Version != version {
		return 0, store.ErrConflict
	}
	provenance, err := e.memoryLessonSource(ctx, source, projectID, role)
	if err != nil {
		return 0, err
	}
	return e.saveMemoryLesson(ctx, view, project, provenance, note, quarantine)
}

func normalizeMemoryNote(note string) (string, error) {
	invalid := errors.New("memory note must be printable UTF-8 and 1 to 400 bytes")
	if len(note) > maxLessonBytes || !utf8.ValidString(note) {
		return "", invalid
	}
	note = store.RedactText(strings.Join(strings.Fields(note), " "))
	if note == "" || len(note) > maxLessonBytes || strings.IndexFunc(note, unicode.IsControl) >= 0 {
		return "", invalid
	}
	return note, nil
}

var errInvalidMemorySource = errors.New("memory source must be a completed attempt for the same project and role")

type lessonSource struct {
	attempt model.Attempt
	version int
}

func (e *Engine) memoryLessonSource(ctx context.Context, source, projectID, role string) (lessonSource, error) {
	record, err := e.Store.Get(ctx, "sessions", source)
	if err != nil {
		return lessonSource{}, err
	}
	attempt, err := store.Decode[model.Attempt](record)
	if err != nil || !memorySourceMatches(attempt, source, projectID, role) || !completedMemorySource(attempt) {
		return lessonSource{}, errInvalidMemorySource
	}
	return lessonSource{attempt: attempt, version: record.Version}, nil
}

func memorySourceMatches(attempt model.Attempt, source, projectID, role string) bool {
	return attempt.AttemptID == source && attempt.ProjectID == projectID && attempt.Role == role
}

func lessonProvenanceMatches(attempt model.Attempt, lesson model.RoleLesson) bool {
	return attempt.Task == lesson.PlanID &&
		attempt.PlanVersion == lesson.PlanVersion &&
		attempt.OperationID == lesson.OperationID &&
		attempt.PolicyHash == lesson.SourcePolicy &&
		attempt.ContextCommit == lesson.SourceCommit
}

func completedMemorySource(attempt model.Attempt) bool {
	if !attempt.Finished || attempt.FinishedAt == "" || attempt.PolicyHash == "" {
		return false
	}
	return attempt.Purpose != "provider_test" && (attempt.Task != "" || attempt.OperationID != "")
}

func (e *Engine) saveMemoryLesson(ctx context.Context, view ProjectMemoryView, project model.Record, provenance lessonSource, note string, quarantine bool) (int, error) {
	attempt := provenance.attempt
	source := attempt.AttemptID
	lesson := model.RoleLesson{AttemptID: source, PlanID: attempt.Task, PlanVersion: attempt.PlanVersion, OperationID: attempt.OperationID,
		SourcePolicy: attempt.PolicyHash, SourceCommit: attempt.ContextCommit, RecordedAt: time.Now().UTC().Format(time.RFC3339Nano), Note: note}
	preconditions := []store.Change{store.VersionPrecondition("sessions", source, provenance.version)}
	if !quarantine {
		evidencePreconditions, err := e.bindLessonEvidence(ctx, &lesson, attempt)
		if err != nil {
			return 0, err
		}
		preconditions = append(preconditions, evidencePreconditions...)
	}
	var added bool
	var err error
	if quarantine {
		added, err = view.addCandidate(lesson, provenance.version)
	} else {
		added, err = view.addOperatorLesson(lesson)
	}
	if err != nil {
		return 0, err
	}
	if !added {
		return view.Version, nil
	}
	return e.saveProjectMemoryView(ctx, view, project, attempt.Role, preconditions...)
}

func (e *Engine) bindLessonEvidence(ctx context.Context, lesson *model.RoleLesson, attempt model.Attempt) ([]store.Change, error) {
	lesson.SourceAttemptEvidence = memoryAttemptEvidence(attempt)
	if attempt.Task == "" {
		return nil, nil
	}
	record, err := e.Store.Get(ctx, "execution_plans", attempt.Task)
	if err != nil {
		return nil, err
	}
	task, err := store.Decode[model.ExecutionPlan](record)
	if err != nil {
		return nil, err
	}
	if task.ID != attempt.Task || task.ProjectID != attempt.ProjectID || task.PlanVersion != attempt.PlanVersion {
		return nil, store.ErrConflict
	}
	preconditions := []store.Change{store.VersionPrecondition("execution_plans", attempt.Task, record.Version)}
	lesson.SourcePlanEvidence = memoryPlanEvidence(task)
	lesson.SourceVerificationID = task.VerificationID
	if task.VerificationID == "" {
		return preconditions, nil
	}
	verification, err := e.Store.Get(ctx, "verification", task.VerificationID)
	if errors.Is(err, store.ErrNotFound) {
		preconditions = append(preconditions, store.VersionPrecondition("verification", task.VerificationID, 0))
		// Keep the reference so recall fails closed until evidence is restored.
		return preconditions, nil
	}
	if err != nil {
		return nil, err
	}
	preconditions = append(preconditions, store.VersionPrecondition("verification", task.VerificationID, verification.Version))
	lesson.SourceVerificationEvidence, err = memoryVerificationEvidence(verification)
	return preconditions, err
}

func memoryAttemptEvidence(attempt model.Attempt) string {
	raw, _ := json.Marshal(struct {
		AttemptID, ProjectID, Role, Task string
		PlanVersion                      int
		OperationID, PolicyHash, Commit  string
		Finished                         bool
		FinishedAt, Status               string
		Success                          *bool
	}{attempt.AttemptID, attempt.ProjectID, attempt.Role, attempt.Task, attempt.PlanVersion, attempt.OperationID,
		attempt.PolicyHash, attempt.ContextCommit, attempt.Finished, attempt.FinishedAt, attempt.Status, attempt.Success})
	return model.Fingerprint(raw)
}

func memoryPlanEvidence(task model.ExecutionPlan) string {
	input := struct {
		ID, ProjectID, IssueTitle, IssueBody string
		PlanVersion                          int
		Plan                                 *model.PlanSpecification
		PlanDocument                         *model.PlanDocument
		Approval                             *model.Provenance
		Selection                            *model.SelectionAuthorization
		Approved                             bool
		VerificationID, ReviewID             string
		Base, ReviewedCommit, Fingerprint    string
	}{task.ID, task.ProjectID, task.Issue.Title, task.Issue.Body, task.PlanVersion, task.Plan, task.PlanDocument, task.Approval,
		task.Selection, task.Approved, task.VerificationID, task.ReviewID, task.Base, task.ReviewedCommit, task.Fingerprint}
	raw, _ := json.Marshal(input)
	return model.Fingerprint(raw)
}

type memoryVerificationSnapshot struct {
	Stage          string               `json:"stage"`
	Provenance     model.Provenance     `json:"provenance"`
	RunnerManifest json.RawMessage      `json:"runner_manifest"`
	RunnerReport   memoryReportSnapshot `json:"runner_report"`
	LegacyReport   memoryReportSnapshot `json:"report"`
}

type memoryReportSnapshot struct {
	Passed  bool            `json:"passed"`
	Results json.RawMessage `json:"results"`
}

func memoryVerificationEvidence(record model.Record) (string, error) {
	evidence, err := store.Decode[memoryVerificationSnapshot](record)
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(evidence)
	if err != nil {
		return "", err
	}
	return model.Fingerprint(raw), nil
}

func (e *Engine) saveProjectMemoryView(ctx context.Context, view ProjectMemoryView, project model.Record, role string, preconditions ...store.Change) (int, error) {
	memory := store.ProjectRoleMemory{Version: view.Version, PolicyHash: view.PolicyHash, PolicyVersion: view.policyVersion, Lessons: view.Lessons, Candidates: view.Candidates}
	checks := []store.Change{
		store.VersionPrecondition("projects", project.ID, project.Version),
		store.VersionPrecondition(policy.ManagedPolicyResource, project.ID, view.policyVersion),
	}
	err := e.Store.SaveProjectRoleMemory(ctx, project.ID, role, memory, append(checks, preconditions...)...)
	return view.Version + 1, err
}

func (view *ProjectMemoryView) addOperatorLesson(lesson model.RoleLesson) (bool, error) {
	for _, current := range view.Lessons {
		if current.AttemptID == lesson.AttemptID {
			if current.Note != lesson.Note {
				return false, errors.New("a lesson already exists for that attempt")
			}
			return false, nil
		}
	}
	view.Lessons = append([]model.RoleLesson{lesson}, view.Lessons...)
	if len(view.Lessons) > maxRoleLessons {
		view.Lessons = view.Lessons[:maxRoleLessons]
	}
	return true, nil
}

func (view *ProjectMemoryView) addCandidate(lesson model.RoleLesson, sourceVersion int) (bool, error) {
	if lesson.SourceCommit == "" || lesson.SourcePolicy != view.PolicyHash {
		return false, errors.New("a candidate requires a source commit and the current approved policy")
	}
	for _, current := range view.Candidates {
		if current.AttemptID == lesson.AttemptID {
			if current.SourceAttemptVersion != sourceVersion {
				return false, errors.New("a candidate already exists for a different revision of that attempt")
			}
			if current.Note != lesson.Note {
				return false, errors.New("a different correction already exists for that attempt")
			}
			return false, nil
		}
	}
	if len(view.Candidates) >= maxRoleLessons {
		return false, errors.New("project role memory candidate limit reached")
	}
	candidate := model.RoleLessonCandidate{RoleLesson: lesson, State: model.LessonQuarantined, Trigger: model.LessonCorrection, SourceAttemptVersion: sourceVersion}
	view.Candidates = append([]model.RoleLessonCandidate{candidate}, view.Candidates...)
	return true, nil
}

func (e *Engine) ClearProjectMemory(ctx context.Context, projectID, role string, version int) (int, error) {
	view, project, err := e.projectMemoryView(ctx, projectID, role)
	if err != nil {
		return 0, err
	}
	if view.Version != version {
		return 0, store.ErrConflict
	}
	if version == 0 {
		return 0, nil
	}
	memory := store.ProjectRoleMemory{Version: version, Lessons: []model.RoleLesson{}}
	err = e.Store.SaveProjectRoleMemory(ctx, projectID, role, memory, store.VersionPrecondition("projects", projectID, project.Version))
	return version + 1, err
}
