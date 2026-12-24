package workflow

import (
	"context"
	"errors"
	"reflect"
	"strings"

	"whirlwind/internal/model"
	"whirlwind/internal/verification"
)

func (run *verificationRun) inspectPatchContract(project model.Project) (string, string, error) {
	provenance := model.Provenance{Task: run.task.ID, PlanVersion: run.task.PlanVersion, Base: run.task.Base,
		Head: run.head, PolicyHash: project.PolicyHash, VerificationID: run.id}
	receipt, err := patchReceiptIdentity(*run.task, project, provenance)
	if err != nil {
		return "", "", err
	}
	plan := run.task.Plan
	var unitPaths []string
	for _, unit := range plan.Units {
		unitPaths = append(unitPaths, unit.AllowedPaths...)
	}
	files, err := inspectContractDelta(run.ctx, run.task.Worktree, run.task.Base, run.head, project.Policy, plan.PatchContract.ProtectedPaths, unitPaths)
	if err != nil {
		return "", "", err
	}
	for _, file := range files {
		if !matchesPatchScope(plan.Where, file) {
			return "", "", errors.New("patch contract unit path is outside the approved Where list: " + file)
		}
	}
	patch, err := run.readContractSnapshot(&receipt)
	if err != nil {
		return "", "", err
	}
	run.patchReceipt = &receipt
	run.patchPolicy = project.Policy
	return strings.Join(files, "\n"), string(patch), nil
}

func (run *verificationRun) readContractSnapshot(receipt *patchContractReceipt) ([]byte, error) {
	tree, err := contractTree(run.ctx, run.task.Worktree, run.head)
	if err != nil {
		return nil, err
	}
	receipt.Tree = tree
	return pinnedContractDiff(run.ctx, run.task.Worktree, run.task.Base, run.head)
}

func pinnedContractDiff(ctx context.Context, repo, base, head string, output ...string) ([]byte, error) {
	args := []string{"diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--no-relative", "--ignore-submodules=none", "--no-color"}
	args = append(args, output...)
	return flightGit(ctx, repo, head, append(args, base, head, "--")...)
}

func readContractCandidateDiff(ctx context.Context, repo, base, head string) (string, string, error) {
	files, err := pinnedContractDiff(ctx, repo, base, head, "--name-only", "-z")
	if err != nil {
		return "", "", err
	}
	patch, err := pinnedContractDiff(ctx, repo, base, head)
	return strings.ReplaceAll(strings.TrimSuffix(string(files), "\x00"), "\x00", "\n"), string(patch), err
}

func (e acceptedReviewEvidence) verificationDiff(ctx context.Context) (string, string, error) {
	if e.frozen.PatchContract == nil {
		return checkedDiff(ctx, e.project.Policy, &e.task)
	}
	return readContractCandidateDiff(ctx, e.project.Path, e.provenance.Base, e.provenance.Head)
}

func (step *taskStep) runnerCandidateDiff(manifest verification.JobManifest) ([]string, string, error) {
	if step.task.Plan == nil || step.task.Plan.PatchContract == nil {
		files, patch, err := checkedDiff(step.ctx, step.project.Policy, &step.task)
		return strings.Fields(files), patch, err
	}
	files, patch, err := readContractCandidateDiff(step.ctx, step.project.Path, manifest.BaseCommit, manifest.CandidateCommit)
	return strings.Split(files, "\n"), patch, err
}

func validatePatchReceipt(ctx context.Context, task model.ExecutionPlan, project model.Project, evidence storedVerificationEvidence) error {
	if task.Plan == nil || task.Plan.PatchContract == nil {
		return nil
	}
	want, err := patchReceiptIdentity(task, project, evidence.Provenance)
	if err != nil {
		return err
	}
	if evidence.PatchReceipt == nil {
		return errors.New("patch contract receipt missing; run verification for this candidate")
	}
	if err := matchReceiptTree(ctx, project.Path, want, *evidence.PatchReceipt); err != nil {
		return err
	}
	return requirePatchChecks(task.Plan.PatchContract, project.Policy, evidence.Report.Results)
}

func matchReceiptTree(ctx context.Context, repo string, want, actual patchContractReceipt) error {
	tree, err := contractTree(ctx, repo, want.Candidate.Head)
	want.Tree = tree
	if err == nil && !reflect.DeepEqual(want, actual) {
		return errors.New("patch contract receipt differs from the approved candidate tree")
	}
	return err
}

func scopeContractStatus(plan model.PlanSpecification, saved *patchContractReceipt, candidate model.LocalFinalization, reason string) string {
	if plan.PatchContract == nil {
		return ""
	}
	if saved == nil {
		return "receipt_missing"
	}
	if reason != "" || !patchReceiptMatchesScope(plan, saved, candidate) {
		return "receipt_unverified"
	}
	return "receipt_matches"
}

func patchReceiptMatchesScope(plan model.PlanSpecification, saved *patchContractReceipt, candidate model.LocalFinalization) bool {
	approvedBase := plan.Approval != nil && plan.Approval.PatchBase == candidate.Base
	matchesTree := saved.Version == patchReceiptVersion && saved.Tree == candidate.Tree
	return approvedBase && matchesTree && saved.ContractDigest == patchContractDigest(plan) && flightProvenance(saved.Candidate, candidate)
}
