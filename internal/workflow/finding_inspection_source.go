package workflow

import (
	"errors"
	"slices"
	"strings"

	"whirlwind/internal/model"
	"whirlwind/internal/policy"
)

var errInspectionSource = errors.New("delegated inspection does not match the approved review and candidate")

func (step *taskStep) scopedInspectionFinding(finding model.Finding) bool {
	if !finding.Blocking || finding.Resolved || step.task.Plan == nil {
		return false
	}
	file := finding.File
	if !flightPath(file) || strings.ContainsAny(file, "\\\r\n") || !policy.AllowedPath(step.project.Policy, file) {
		return false
	}
	for _, unit := range step.task.Plan.Units {
		for _, pattern := range unit.AllowedPaths {
			if policy.Match(pattern, file) {
				return true
			}
		}
	}
	return false
}

func (step *taskStep) inspectionSource(work *model.ReviewInspection) (model.Review, error) {
	if !step.pendingInspectionMatches(work) {
		return model.Review{}, errInspectionSource
	}
	if err := step.ensureReadOnly(work.Source.Head); err != nil {
		return model.Review{}, err
	}
	review, err := step.loadReview(step.ctx, step.task)
	if err != nil {
		return model.Review{}, err
	}
	return review, step.validateInspectionSource(work, review)
}

func (step *taskStep) pendingInspectionMatches(work *model.ReviewInspection) bool {
	if work.State != "pending" || !step.task.HasSelection() || !step.task.ChecksPassed {
		return false
	}
	return step.inspectionMatches(work, step.task.ReviewedCommit) &&
		work.Source.VerificationID == step.task.VerificationID && step.scopedInspectionFinding(work.Finding)
}

func (step *taskStep) validateInspectionSource(work *model.ReviewInspection, review model.Review) error {
	if err := validateReviewPolicy(review, step.project); err != nil {
		return err
	}
	if !reviewProposedInspection(work, review) {
		return errInspectionSource
	}
	report, _, err := step.loadVerificationEvidence(step.ctx, step.task, step.project)
	if err == nil && !report.Passed {
		err = errors.New("delegated review inspection requires passing candidate verification")
	}
	return err
}

func reviewProposedInspection(work *model.ReviewInspection, review model.Review) bool {
	index := slices.IndexFunc(review.Findings, func(f model.Finding) bool { return f.ID == work.Finding.ID })
	if review.InspectFinding != work.Finding.ID || index < 0 {
		return false
	}
	finding := review.Findings[index]
	if !finding.Blocking || finding.Resolved {
		return false
	}
	return finding.File == work.Finding.File && finding.Message == work.Finding.Message
}

func (step *taskStep) inspectionMatches(work *model.ReviewInspection, head string) bool {
	if !localPlanApproved(step.task) || work.PlanHash != step.task.ApprovedPlanHash() {
		return false
	}
	if work.Source.Head != head || work.Source.ReviewID != step.task.ReviewID {
		return false
	}
	return provenanceMatchesTask(&work.Source, step.task) && provenanceMatchesProject(&work.Source, step.project)
}
