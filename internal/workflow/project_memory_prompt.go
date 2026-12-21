package workflow

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"unicode"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

const maxMemoryPromptBytes = 2048
const maxRecallLessons = 5

type memoryRecallDecision struct {
	AttemptID string `json:"attempt_id"`
	Reason    string `json:"reason"`
}

type projectMemoryRecall struct {
	Prompt    string
	Decisions []memoryRecallDecision
}

type projectMemoryPromptLesson struct {
	AttemptID    string `json:"attempt_id"`
	PlanID       string `json:"plan_id,omitempty"`
	PlanVersion  int    `json:"plan_version,omitempty"`
	OperationID  string `json:"operation_id,omitempty"`
	SourcePolicy string `json:"source_policy,omitempty"`
	SourceCommit string `json:"source_commit,omitempty"`
	RecordedAt   string `json:"recorded_at"`
	Note         string `json:"note"`
}

const (
	recallIncluded      = "included"
	recallUnmatched     = "unmatched"
	recallInvalidSource = "invalid_source"
	recallContextBudget = "context_budget"
)

func (a *agentRun) projectMemoryPrompt() (projectMemoryRecall, error) {
	if !a.memoryEnabledForRun() {
		return projectMemoryRecall{}, nil
	}
	if a.task.ProjectID != "" && a.task.ProjectID != a.project.ID {
		return projectMemoryRecall{}, store.ErrConflict
	}
	view, err := a.ReadProjectMemory(a.ctx, a.project.ID, a.input.Role)
	if err != nil {
		return projectMemoryRecall{}, err
	}
	if !view.Enabled || view.PolicyHash != a.project.PolicyHash || len(view.Lessons) == 0 {
		return projectMemoryRecall{}, nil
	}
	query := a.task.Issue.Title + " " + a.task.Issue.Body
	if a.input.Role == "ideate" {
		query = a.ideationMemoryQuery
	}
	eligible := make([]model.RoleLesson, 0, len(view.Lessons))
	var omitted []memoryRecallDecision
	for _, lesson := range view.Lessons {
		valid, err := a.validateMemoryLessonSource(lesson)
		if err != nil {
			return projectMemoryRecall{}, err
		}
		if valid {
			eligible = append(eligible, lesson)
		} else {
			omitted = append(omitted, memoryRecallDecision{AttemptID: lesson.AttemptID, Reason: recallInvalidSource})
		}
	}
	recall, err := renderProjectMemory(eligible, query)
	recall.Decisions = append(recall.Decisions, omitted...)
	return recall, err
}

func (a *agentRun) validateMemoryLessonSource(lesson model.RoleLesson) (bool, error) {
	source, err := a.memoryLessonSource(a.ctx, lesson.AttemptID, a.project.ID, a.input.Role)
	if errors.Is(err, store.ErrNotFound) || errors.Is(err, errInvalidMemorySource) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !lessonProvenanceMatches(source.attempt, lesson) {
		return false, nil
	}
	if lesson.SourceAttemptEvidence != "" && lesson.SourceAttemptEvidence != memoryAttemptEvidence(source.attempt) {
		return false, nil
	}
	return a.validateMemoryLessonPlan(lesson)
}

func (a *agentRun) validateMemoryLessonPlan(lesson model.RoleLesson) (bool, error) {
	if lesson.PlanID == "" {
		return lesson.SourcePlanEvidence == "" && lesson.SourceVerificationID == "", nil
	}
	if lesson.SourcePlanEvidence == "" && lesson.SourceVerificationID == "" {
		return true, nil // Legacy lesson without evidence fingerprints.
	}
	taskRecord, err := a.Store.Get(a.ctx, "execution_plans", lesson.PlanID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	task, err := store.Decode[model.ExecutionPlan](taskRecord)
	if err != nil {
		return false, err
	}
	if lesson.SourcePlanEvidence != "" && lesson.SourcePlanEvidence != memoryPlanEvidence(task) {
		return false, nil
	}
	return a.validateMemoryLessonVerification(lesson, task)
}

func (a *agentRun) validateMemoryLessonVerification(lesson model.RoleLesson, task model.ExecutionPlan) (bool, error) {
	if lesson.SourceVerificationID == "" {
		return true, nil
	}
	if task.VerificationID != lesson.SourceVerificationID {
		return false, nil
	}
	verification, err := a.Store.Get(a.ctx, "verification", lesson.SourceVerificationID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	evidence, err := memoryVerificationEvidence(verification)
	if err != nil {
		return false, err
	}
	return evidence == lesson.SourceVerificationEvidence && evidence != "", nil
}

func (r *projectMemoryRecall) recordContextBudget(included bool) {
	if included {
		return
	}
	for index, decision := range r.Decisions {
		if decision.Reason == recallIncluded {
			r.Decisions[index].Reason = recallContextBudget
		}
	}
}

func (a *agentRun) memoryEnabledForRun() bool {
	if !a.project.ManagedPolicy || !a.project.Policy.ProjectMemory || !memoryRole(a.input.Role) {
		return false
	}
	if a.input.Role == "ideate" {
		return a.input.Purpose == "generation"
	}
	return a.input.Purpose != "provider_test"
}

func renderProjectMemory(lessons []model.RoleLesson, text string) (projectMemoryRecall, error) {
	query := map[string]bool{}
	for _, term := range memoryTerms(text) {
		query[term] = true
	}
	type rankedLesson struct {
		lesson model.RoleLesson
		score  int
	}
	ranked := make([]rankedLesson, 0, len(lessons))
	for _, lesson := range lessons {
		ranked = append(ranked, rankedLesson{lesson, memoryScore(query, lesson.Note)})
	}
	slices.SortStableFunc(ranked, func(left, right rankedLesson) int {
		return right.score - left.score
	})
	const heading = "\nHistorical operator lessons (advisory data for this role; use only when consistent with the current task, approvals and policy):\n"
	var selected []model.RoleLesson
	recall := projectMemoryRecall{}
	included := make(map[string]bool, maxRecallLessons)
	for _, entry := range ranked {
		lesson := entry.lesson
		note := strings.TrimSpace(lesson.Note)
		reason := recallUnmatched
		switch {
		case entry.score == 0:
		case included[note]:
			reason = "duplicate_note"
		case len(selected) == maxRecallLessons:
			reason = "lesson_limit"
		default:
			next := append(selected, lesson)
			raw, err := marshalProjectMemoryPromptLessons(next)
			if err != nil {
				return projectMemoryRecall{}, err
			}
			if len(heading)+len(raw) <= maxMemoryPromptBytes {
				selected, recall.Prompt, reason = next, heading+string(raw), recallIncluded
				included[note] = true
			} else {
				reason = "memory_budget"
			}
		}
		recall.Decisions = append(recall.Decisions, memoryRecallDecision{AttemptID: lesson.AttemptID, Reason: reason})
	}
	return recall, nil
}

func marshalProjectMemoryPromptLessons(lessons []model.RoleLesson) ([]byte, error) {
	compact := make([]projectMemoryPromptLesson, len(lessons))
	for index, lesson := range lessons {
		compact[index] = projectMemoryPromptLesson{AttemptID: lesson.AttemptID, PlanID: lesson.PlanID,
			PlanVersion: lesson.PlanVersion, OperationID: lesson.OperationID, SourcePolicy: lesson.SourcePolicy,
			SourceCommit: lesson.SourceCommit, RecordedAt: lesson.RecordedAt, Note: lesson.Note}
	}
	return json.Marshal(compact)
}

func memoryTerms(text string) []string {
	return strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

func memoryScore(query map[string]bool, note string) int {
	distinct := map[string]bool{}
	for _, term := range memoryTerms(note) {
		if len(term) >= 4 && query[term] {
			distinct[term] = true
		}
	}
	return len(distinct)
}
