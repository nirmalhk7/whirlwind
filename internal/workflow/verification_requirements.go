package workflow

import (
	"context"
	"errors"
	"fmt"

	"whirlwind/internal/model"
	"whirlwind/internal/verification"
)

type storedVerificationEvidence struct {
	Stage        string                `json:"stage"`
	Error        string                `json:"error"`
	Report       verification.Report   `json:"report"`
	Provenance   model.Provenance      `json:"provenance"`
	PatchReceipt *patchContractReceipt `json:"patch_contract_receipt"`
}

func (run *verificationRun) candidateDiff(project model.Project) (string, string, error) {
	if run.task.Plan == nil || run.task.Plan.PatchContract == nil {
		return checkedDiff(run.ctx, project.Policy, run.task)
	}
	return run.inspectPatchContract(project)
}

type patchContractCheckFailure struct{ error }

func (failure patchContractCheckFailure) Unwrap() error { return failure.error }

func (run *verificationRun) contractCheckError(report verification.Report, prior error) error {
	if prior != nil || run.task.Plan == nil || run.task.Plan.PatchContract == nil {
		return prior
	}
	if run.patchReceipt == nil {
		return errors.New("successful verification requires a patch contract receipt")
	}
	if err := requirePatchChecks(run.task.Plan.PatchContract, run.patchPolicy, report.Results); err != nil {
		return patchContractCheckFailure{err}
	}
	return nil
}

func (run *verificationRun) finishHandoff(report verification.Report, observeErr error, sameCandidate bool) error {
	if observeErr == nil {
		return run.handoff(report)
	}
	var boundFailure patchContractCheckFailure
	// A rejected check can still provide Coding feedback for the verified candidate.
	if sameCandidate && errors.As(observeErr, &boundFailure) {
		return errors.Join(observeErr, run.handoff(report))
	}
	return observeErr
}

func (e *Engine) verifyStoredEvidence(ctx context.Context, task model.ExecutionPlan, project model.Project, evidence storedVerificationEvidence) error {
	if err := validatePatchReceipt(ctx, task, project, evidence); err != nil {
		return err
	}
	if project.Policy.OfflineDockerImage != "" {
		step := taskStep{Engine: e, ctx: ctx, task: task, project: project}
		if err := step.validateReviewRunnerReport(evidence.Provenance.Head); err != nil {
			return err
		}
	}
	return e.validateQltyEvidence(ctx, task, evidence.Report)
}

func (e *Engine) verificationChecks(ctx context.Context, project model.Project, task *model.ExecutionPlan) ([]model.Check, error) {
	if project.Policy.OfflineDockerImage != "" && (task.IdeaID == "" || task.PlanDocument == nil) {
		return nil, fmt.Errorf("%w: offline verification requires an approved canonical idea plan", verification.ErrJobSetup)
	}
	var plan model.PlanSpecification
	if task.Plan != nil {
		plan = *task.Plan
	}
	if err := e.validateContractCandidateUnits(ctx, project, *task); err != nil {
		return nil, fmt.Errorf("%w: %w", verification.ErrJobSetup, err)
	}
	if task.IdeaID == "" {
		return planVerificationChecks(project.Policy, plan)
	}
	return project.Policy.Checks, validatePlanCommandReferences(project.Policy, plan)
}

func (e *Engine) validateContractVerificationApproval(ctx context.Context, task model.ExecutionPlan) error {
	if _, err := e.loadFrozenPlan(ctx, task); err != nil {
		return err
	}
	return e.validateApprovalConfiguration(ctx, task)
}

func (e *Engine) validateContractCandidateUnits(ctx context.Context, project model.Project, task model.ExecutionPlan) error {
	if task.Plan == nil || task.Plan.PatchContract == nil {
		return nil
	}
	if err := e.validateContractVerificationApproval(ctx, task); err != nil {
		return err
	}
	return e.validateIntegratedUnitCheckpoints(ctx, project, task, true)
}
