package workflow

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"whirlwind/internal/model"
)

// previousReview uses the task's durable review pointer when present. A broken
// pointer must not silently discard outstanding findings.
func (step *taskStep) previousReview() (string, error) {
	id := fmt.Sprintf("%s:%d", step.task.ID, step.task.PlanVersion)
	if step.task.ReviewID == "" {
		return step.latestReview(step.ctx, id)
	}
	return step.loadActiveReview(id)
}

func (step *taskStep) loadActiveReview(id string) (string, error) {
	if !strings.HasPrefix(step.task.ReviewID, id+":") || len(step.task.ReviewID) == len(id)+1 {
		return "", errors.New("active review does not belong to the current plan version")
	}
	record, err := step.Store.Get(step.ctx, "reviews", step.task.ReviewID)
	if err != nil {
		return "", fmt.Errorf("load active review: %w", err)
	}
	var review model.Review
	if err := json.Unmarshal(record.Data, &review); err != nil {
		return "", fmt.Errorf("decode active review: %w", err)
	}
	if review.Provenance == nil || review.Provenance.Task != step.task.ID || review.Provenance.PlanVersion != step.task.PlanVersion || review.Provenance.ReviewID != step.task.ReviewID {
		return "", errors.New("active review provenance does not match the current plan")
	}
	return string(record.Data), nil
}

func (step *taskStep) mergePreviousReview(review model.Review, snapshot reviewSnapshot) (model.Review, error) {
	previousJSON, err := step.previousReview()
	if err != nil {
		return review, err
	}
	var previous model.Review
	if previousJSON != "[]" {
		if err := json.Unmarshal([]byte(previousJSON), &previous); err != nil {
			return review, err
		}
	}
	review.Findings = append(review.Findings, additionalFileFindings(snapshot.AdditionalFiles, review.AdditionalFiles, previous.Findings)...)
	review.Findings = MergeFindings(previous.Findings, review.Findings)
	err = step.checkReviewRegressions(&review, snapshot.Commit)
	return review, err
}
