package workflow

import (
	"context"
	"errors"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

const maxPortableEntries = 256
const maxPortableLinks = 2048

// ExportDeliveryEvidence projects an existing delivery without reading artifact
// bodies, running checks, or consulting the current approval for the project.
func (e *Engine) ExportDeliveryEvidence(ctx context.Context, planID string, version int, commit string) (model.PortableEvidence, error) {
	bundle := model.PortableEvidence{Version: 1, Status: "missing"}
	if planID == "" || len(planID) > 128 || version < 1 || !flightObjectID(commit) {
		return bundle, errors.New("evidence export requires a plan ID, plan version and full delivered commit ID")
	}
	record, err := e.Store.Get(ctx, "execution_plans", planID)
	if err == nil {
		plan, decodeErr := store.Decode[model.ExecutionPlan](record)
		if decodeErr != nil {
			return bundle, decodeErr
		}
		bundle.IdeaCRC32 = model.IdeaCRC32(plan.IdeaID)
	} else if !errors.Is(err, store.ErrNotFound) {
		return bundle, err
	}
	receipt, err := e.flightDelivery(ctx, planID, version)
	switch {
	case errors.Is(err, store.ErrNotFound):
		bundle.Reason = "delivery_unavailable"
	case err != nil:
		return bundle, err
	case receipt.PlanID != planID || receipt.PlanVersion != version || receipt.Commit != commit:
		bundle.Reason = "delivery_commit_mismatch"
	case !portableReceipt(receipt):
		bundle.Reason = "delivery_provenance_unavailable"
	}
	if bundle.Reason != "" {
		return bundle, nil
	}
	found, err := e.portableTrees(ctx, receipt)
	if err != nil {
		return bundle, err
	}
	if !found {
		bundle.Reason = "git_snapshot_unavailable"
		return bundle, nil
	}
	adherence, proof, reason, err := e.flightEvidence(ctx, receipt)
	if err != nil || reason != "" {
		bundle.Reason = reason
		return bundle, err
	}
	criteria, ok := portableCriteria(adherence, proof)
	if !ok {
		bundle.Reason = "evidence_limit"
		return bundle, nil
	}
	bundle.Revision = &model.EvidenceRevision{
		PlanVersion: version, DocumentSHA256: receipt.DocumentHash, ConfigurationSHA256: receipt.ConfigurationHash,
		PolicySHA256: receipt.PolicyHash, BaseCommit: receipt.Base, CandidateCommit: receipt.ReviewedCommit,
		CandidateTree: receipt.Tree, DeliveredCommit: receipt.Commit, DeliveredTree: receipt.Tree,
	}
	if proof.Manifest != nil {
		bundle.Revision.RunnerManifestSHA256 = proof.Runner.ManifestHash
	}
	bundle.Status, bundle.Criteria = "available", criteria
	for _, result := range proof.Report.Results {
		check := proof.check(result.Name)
		artifact := model.EvidenceArtifact{State: "unverified"}
		if check.Status == "passed" || check.Status == "not_passed" {
			artifact = e.portableArtifact(ctx, receipt.VerificationID, proof, check)
		}
		bundle.Checks = append(bundle.Checks, model.EvidenceCheck{Status: check.Status, Artifact: artifact})
	}
	return bundle, nil
}

func portableReceipt(receipt model.LocalFinalization) bool {
	return receipt.ReviewID != "" && receipt.VerificationID != "" &&
		flightObjectID(receipt.Base) && flightObjectID(receipt.Tree) && flightObjectID(receipt.ReviewedCommit) &&
		portableSHA256(receipt.DocumentHash) && portableSHA256(receipt.ConfigurationHash) && portableSHA256(receipt.PolicyHash)
}

func portableSHA256(value string) bool {
	return len(value) == 64 && flightObjectID(value)
}

func (e *Engine) portableTrees(ctx context.Context, receipt model.LocalFinalization) (bool, error) {
	if receipt.Worktree != "" && validateFlightTrees(ctx, receipt.Worktree, receipt) == nil {
		return true, nil
	}
	record, err := e.Store.Get(ctx, "projects", receipt.ProjectID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	project, err := store.Decode[model.Project](record)
	if err != nil {
		return false, err
	}
	return project.Path != "" && project.Path != receipt.Worktree && validateFlightTrees(ctx, project.Path, receipt) == nil, nil
}

// Criteria are in approved plan order. The links reflect explicitly recorded
// reviewer check associations. Line and hunk validation belongs to trace.
func portableCriteria(adherence model.Adherence, proof flightVerification) ([]model.EvidenceCriterion, bool) {
	if len(adherence.Results) > maxPortableEntries || len(proof.Report.Results) > maxPortableEntries {
		return nil, false
	}
	var criteria []model.EvidenceCriterion
	links := 0
	for _, result := range adherence.Results {
		criterion := model.EvidenceCriterion{Judgment: result.Status}
		seen := make(map[string]bool)
		resolved := make(map[int]model.EvidenceCheckLink)
		unresolved := make(map[string]bool)
		for _, trace := range result.Trace {
			for _, name := range trace.Checks {
				if name == "" || seen[name] {
					continue
				}
				links++
				if links > maxPortableLinks {
					return nil, false
				}
				seen[name] = true
				check := proof.check(name)
				if check.ResultIndex == nil {
					unresolved[check.Status] = true
					continue
				}
				resolved[*check.ResultIndex] = model.EvidenceCheckLink{Status: check.Status, ResultIndex: check.ResultIndex}
			}
		}
		// Preserve positional check order and one marker per unresolved state
		// without carrying the order or count of unrecognized private labels.
		for index := range proof.Report.Results {
			if link, ok := resolved[index]; ok {
				criterion.Checks = append(criterion.Checks, link)
			}
		}
		for _, status := range []string{"ambiguous", "missing"} {
			if unresolved[status] {
				criterion.Checks = append(criterion.Checks, model.EvidenceCheckLink{Status: status})
			}
		}
		if len(criterion.Checks) == 0 {
			criterion.Checks = append(criterion.Checks, model.EvidenceCheckLink{Status: "missing"})
		}
		criteria = append(criteria, criterion)
	}
	return criteria, true
}

func (e *Engine) portableArtifact(ctx context.Context, verificationID string, proof flightVerification, check model.FlightCheck) model.EvidenceArtifact {
	artifact, err := e.flightArtifact(ctx, verificationID, proof, check)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return model.EvidenceArtifact{State: "missing"}
	case err != nil || !portableSHA256(artifact.SHA256) || artifact.Bytes < 0:
		return model.EvidenceArtifact{State: "unverified"}
	case artifact.Truncated:
		return model.EvidenceArtifact{State: "truncated", SHA256: artifact.SHA256, Bytes: &artifact.Bytes}
	default:
		return model.EvidenceArtifact{State: "recorded", SHA256: artifact.SHA256, Bytes: &artifact.Bytes}
	}
}
