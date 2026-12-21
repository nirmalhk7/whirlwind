package workflow

import (
	"encoding/json"
	"slices"
	"strings"
	"unicode"

	"whirlwind/internal/model"
)

type memoryQuery map[string]bool

func renderProjectMemory(lessons []model.RoleLesson, text string) (projectMemoryRecall, error) {
	query := memoryQuery{}
	for _, term := range memoryTerms(text) {
		query[term] = true
	}
	type rankedLesson struct {
		lesson model.RoleLesson
		score  int
	}
	ranked := make([]rankedLesson, 0, len(lessons))
	for _, lesson := range lessons {
		ranked = append(ranked, rankedLesson{lesson, query.score(lesson.Note)})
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

func (query memoryQuery) score(note string) int {
	distinct := map[string]bool{}
	for _, term := range memoryTerms(note) {
		if len(term) >= 4 && query[term] {
			distinct[term] = true
		}
	}
	return len(distinct)
}
