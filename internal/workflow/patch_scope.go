package workflow

import (
	"context"
	"errors"
	"strings"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

const maxScopeEntries = 512

// InspectPatchScope reads the approved version and stored host records. A
// caller supplies a full commit already pinned by Review, verification, or
// delivery. This inspection never becomes an input to the workflow gates.
func (e *Engine) InspectPatchScope(ctx context.Context, id string, version int, commit string) (model.PatchScopeReport, error) {
	report := model.PatchScopeReport{
		Status: "unavailable", PlanVersion: version, Commit: commit,
		ApprovedPlan: "unknown", Review: "unknown", Verification: "unknown", Paths: []model.PatchScopePath{},
	}
	if id == "" || len(id) > 128 || version < 1 || !flightObjectID(commit) {
		return report, errors.New("patch scope requires a plan ID, plan version and full commit ID")
	}
	receipt, reason, err := e.patchScopeReceipt(ctx, id, version, commit)
	if err != nil || reason != "" {
		report.Reason = reason
		return report, err
	}
	report.Base, report.CandidateCommit = receipt.Base, receipt.ReviewedCommit
	report.ReviewID, report.VerificationID = receipt.ReviewID, receipt.VerificationID
	repo, err := e.patchScopeSnapshot(ctx, &receipt)
	if err != nil || repo == "" {
		report.Reason = "git_snapshot_unavailable"
		return report, err
	}
	report.Tree = receipt.Tree
	paths, err := changedScopePaths(ctx, repo, receipt)
	if err != nil {
		report.Reason = "changed_paths_unavailable"
		return report, ctx.Err()
	}
	judgments, proof, err := e.patchScopeEvidence(ctx, receipt, &report)
	if err != nil {
		return report, err
	}
	links, ok := scopePathLinks(paths, judgments)
	if !ok {
		report.Reason = "association_limit"
		return report, nil
	}
	for _, changed := range paths {
		row := inspectScopePath(ctx, repo, receipt, changed, links[changed.name], report.Verification, proof)
		report.Paths = append(report.Paths, row)
	}
	if err := ctx.Err(); err != nil {
		return report, err
	}
	report.Status = "available"
	return report, nil
}

func (e *Engine) patchScopeReceipt(ctx context.Context, id string, version int, commit string) (model.LocalFinalization, string, error) {
	receipt, err := e.flightDelivery(ctx, id, version)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return receipt, "", err
	}
	if err == nil && receipt.PlanID == id && receipt.PlanVersion == version &&
		(commit == receipt.Commit || commit == receipt.ReviewedCommit) {
		if !flightObjectID(receipt.Base) || !flightObjectID(receipt.Commit) ||
			!flightObjectID(receipt.ReviewedCommit) || !flightObjectID(receipt.Tree) {
			return receipt, "delivery_provenance_unavailable", nil
		}
		return receipt, "", nil
	}
	return e.activeScopeReceipt(ctx, id, version, commit)
}

func (e *Engine) activeScopeReceipt(ctx context.Context, id string, version int, commit string) (model.LocalFinalization, string, error) {
	var receipt model.LocalFinalization
	record, err := e.Store.Get(ctx, "execution_plans", id)
	if errors.Is(err, store.ErrNotFound) {
		return receipt, "candidate_unavailable", nil
	}
	if err != nil {
		return receipt, "", err
	}
	task, err := store.Decode[model.ExecutionPlan](record)
	if err != nil {
		return receipt, "", err
	}
	if task.ID != id || task.PlanVersion != version || task.ProjectID == "" || task.ApprovedPlanHash() == "" || !flightObjectID(task.Base) {
		return receipt, "approved_candidate_unavailable", nil
	}
	projectRecord, err := e.Store.Get(ctx, "projects", task.ProjectID)
	if errors.Is(err, store.ErrNotFound) {
		return receipt, "project_unavailable", nil
	}
	if err != nil {
		return receipt, "", err
	}
	project, err := store.Decode[model.Project](projectRecord)
	if err != nil {
		return receipt, "", err
	}
	receipt = model.LocalFinalization{
		PlanID: id, PlanVersion: version, ProjectID: task.ProjectID,
		DocumentHash: task.ApprovedPlanHash(), ConfigurationHash: verificationConfigurationHash(task),
		PolicyHash: project.PolicyHash, Base: task.Base, Worktree: task.Worktree,
		Commit: commit, ReviewedCommit: commit, ReviewID: task.ReviewID, VerificationID: task.VerificationID,
	}
	if commit != task.ReviewedCommit {
		// Candidate verification can finish before any review is saved.
		proof, reason, err := e.flightVerificationRecord(ctx, task.VerificationID)
		if err != nil {
			return receipt, "", err
		}
		if reason != "" || receipt.PolicyHash == "" || !flightProvenance(proof.Provenance, receipt) {
			return receipt, "candidate_commit_mismatch", nil
		}
	}
	return receipt, "", nil
}

func (e *Engine) patchScopeSnapshot(ctx context.Context, receipt *model.LocalFinalization) (string, error) {
	if pinScopeTrees(ctx, receipt.Worktree, receipt) {
		return receipt.Worktree, nil
	}
	record, err := e.Store.Get(ctx, "projects", receipt.ProjectID)
	if errors.Is(err, store.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	project, err := store.Decode[model.Project](record)
	if err == nil && project.Path != receipt.Worktree && pinScopeTrees(ctx, project.Path, receipt) {
		return project.Path, nil
	}
	return "", err
}

func pinScopeTrees(ctx context.Context, repo string, receipt *model.LocalFinalization) bool {
	if repo == "" {
		return false
	}
	pinned := *receipt
	if pinned.Tree == "" {
		tree, err := flightGit(ctx, repo, pinned.Commit, "rev-parse", "--verify", pinned.Commit+"^{tree}")
		pinned.Tree = strings.TrimSpace(string(tree))
		if err != nil || !flightObjectID(pinned.Tree) {
			return false
		}
	}
	if validateFlightTrees(ctx, repo, pinned) != nil {
		return false
	}
	receipt.Tree = pinned.Tree
	return true
}

func (e *Engine) patchScopeEvidence(ctx context.Context, receipt model.LocalFinalization, report *model.PatchScopeReport) ([]model.RequirementResult, flightVerification, error) {
	plan, reason, err := e.flightApprovedPlan(ctx, receipt)
	if err != nil {
		return nil, flightVerification{}, err
	}
	if reason != "" {
		report.ApprovedPlan = reason
		return nil, flightVerification{}, nil
	}
	report.ApprovedPlan, report.ApprovedHash = "available", receipt.DocumentHash
	proof, verifyReason, err := e.flightVerification(ctx, receipt)
	if err != nil {
		return nil, flightVerification{}, err
	}
	report.Verification = scopeRecordState(verifyReason)
	report.PatchContract = scopeContractStatus(plan, proof.PatchReceipt, receipt, verifyReason)
	if receipt.ReviewID == "" {
		report.Review = "review_unavailable"
		return nil, proof, nil
	}
	review, reason, err := e.flightReviewRecord(ctx, receipt)
	if err != nil || reason != "" {
		report.Review = scopeRecordState(reason)
		return nil, proof, err
	}
	// Normalize the frozen criterion judgments without scoring the evidence
	// for delivery. The review record has already been revision-checked.
	approved, err := approvedRequirementIDs(plan.Requirements)
	if err != nil {
		report.Review = "approved_criteria_invalid"
		return nil, proof, nil
	}
	judgments, err := requirementJudgments(review.Requirements, approved)
	if err != nil {
		report.Review = "review_judgments_invalid"
		return nil, proof, nil
	}
	report.Review = "available"
	var result []model.RequirementResult
	for _, criterion := range plan.Requirements {
		if judgment, ok := judgments[criterion.ID]; ok {
			result = append(result, judgment)
		}
	}
	return result, proof, nil
}

func scopeRecordState(reason string) string {
	if reason == "" {
		return "available"
	}
	return reason
}

func scopeCheckStatus(verificationState string, proof flightVerification, name string) model.EvidenceCheckLink {
	if name == "" {
		return model.EvidenceCheckLink{Status: "missing"}
	}
	switch verificationState {
	case "available":
		check := proof.check(name)
		return model.EvidenceCheckLink{Status: check.Status, ResultIndex: check.ResultIndex}
	case "verification_provenance_mismatch":
		return model.EvidenceCheckLink{Status: "stale"}
	case "verification_incomplete":
		return model.EvidenceCheckLink{Status: "incomplete"}
	default:
		return model.EvidenceCheckLink{Status: "missing"}
	}
}
