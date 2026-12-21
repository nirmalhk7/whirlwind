package workflow

import (
	"errors"
	"slices"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

const findingInspectionPurpose = "finding_inspection"

func (step *taskStep) canProposeFindingInspection() bool {
	if step.task.Stage != "review" || !step.task.ChecksPassed || step.task.ReviewInspection != nil {
		return false
	}
	return step.task.HasSelection() && localPlanApproved(step.task)
}

func (step *taskStep) queueFindingInspection(review model.Review) bool {
	if !step.canProposeFindingInspection() || review.InspectFinding == "" || !flightObjectID(step.task.ReviewedCommit) {
		return false
	}
	index := slices.IndexFunc(review.Findings, func(f model.Finding) bool { return f.ID == review.InspectFinding })
	if index < 0 || !step.scopedInspectionFinding(review.Findings[index]) {
		return false
	}
	step.task.ReviewInspection = &model.ReviewInspection{
		State: "pending", Finding: review.Findings[index], PlanHash: step.task.ApprovedPlanHash(),
		Source: model.Provenance{
			Task: step.task.ID, PlanVersion: step.task.PlanVersion, Base: step.task.Base, Head: step.task.ReviewedCommit,
			PolicyHash: step.project.PolicyHash, ReviewID: step.task.ReviewID, VerificationID: step.task.VerificationID,
		},
	}
	step.task.Handoff.NextAction = "Independently inspect one scoped finding before Coder repair"
	return true
}

func (step *taskStep) inspectFinding() error {
	work := step.task.ReviewInspection
	review, err := step.inspectionSource(work)
	if err != nil {
		return err
	}
	id := findingInspectionPurpose + ":" + digest([]any{step.task.ID, step.task.PlanVersion})
	claimed, err := step.claimFindingInspection(id, work.Source)
	if err != nil {
		return err
	}
	var result *model.InspectionResult
	var attempt string
	if claimed {
		result, attempt, err = step.runFindingInspection(id, work)
		if err != nil {
			return err
		}
	}
	return step.finishFindingInspection(work, review, result, attempt)
}

func (step *taskStep) finishFindingInspection(work *model.ReviewInspection, review model.Review, result *model.InspectionResult, attempt string) error {
	// An optional inspection spent by an earlier owner falls back to Coder repair.
	work.Result, work.AttemptID, work.State = result, attempt, "unavailable"
	if result == nil || result.Disposition == "confirmed" {
		if result != nil {
			work.State = "confirmed"
		}
		return step.applyReview(review)
	}
	work.State = "dismissed"
	// Cancel the conditional repair. The original blocker stays in the saved
	// review until a full Reviewer pass independently and explicitly resolves it.
	step.task.Handoff.NextAction = "Reassess the original finding and all approved requirements"
	return nil
}

func (step *taskStep) claimFindingInspection(id string, source model.Provenance) (bool, error) {
	err := step.Store.Write(step.ctx, []store.Change{
		store.VersionPrecondition("execution_plans", step.task.ID, step.record.Version),
		{Kind: "checkpoints", ID: id, Value: source},
	}, nil)
	if errors.Is(err, store.ErrConflict) {
		return false, nil
	}
	return err == nil, err
}

func (step *taskStep) findingInspectionInstructions() string {
	if !step.canProposeFindingInspection() {
		return ""
	}
	return "\nIf one current blocking finding in an approved unit file needs independent inspection before asking the Coder to change it, optionally return inspect_finding with its exact finding ID. The inspection will cover only that file and the current candidate."
}

func (step *taskStep) applyReviewOrQueueInspection(review model.Review) error {
	if step.queueFindingInspection(review) {
		return nil
	}
	return step.applyReview(review)
}

func (step *taskStep) reviewOrInspect() (bool, error) {
	if step.task.ReviewInspection.Open() {
		return false, step.inspectFinding()
	}
	return step.review()
}

func (step *taskStep) runWithInspectionGuard(handler func() (bool, error)) (bool, error) {
	if step.task.ReviewInspection.Open() && step.task.Stage != "review" {
		return true, errors.New("delegated review inspection requires the review stage")
	}
	return handler()
}

func validateReviewAcceptance(task model.ExecutionPlan) error {
	if task.ReviewInspection.Open() {
		return errors.New("complete the delegated review inspection before accepting the candidate")
	}
	if taskHasApprovedReview(task) {
		return nil
	}
	if localPlanApproved(task) && task.VerificationID == "" {
		return errors.New("approved candidate has no saved verification ID; run approved verification before finalization")
	}
	return errors.New("task lacks an approved plan and completed review evidence")
}
