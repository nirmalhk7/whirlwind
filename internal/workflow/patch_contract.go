package workflow

import (
	"context"
	"errors"
	"fmt"

	"slices"
	"strings"

	"whirlwind/internal/model"
	"whirlwind/internal/policy"
	"whirlwind/internal/verification"
)

const patchReceiptVersion = 2

type patchContractReceipt struct {
	Version        int              `json:"version"`
	Candidate      model.Provenance `json:"candidate"`
	ContractDigest string           `json:"contract_digest"`
	Tree           string           `json:"tree"`
}

func (e *Engine) codingBase(ctx context.Context, p model.Project, task *model.ExecutionPlan) (string, error) {
	if task.Plan == nil || task.Plan.PatchContract == nil {
		return e.base(ctx, p)
	}
	if task.Plan.Approval == nil || !flightObjectID(task.Plan.Approval.PatchBase) {
		return "", errors.New("patch contract is missing its approved base")
	}
	return task.Plan.Approval.PatchBase, nil
}

func patchCheck(p model.Policy, name string) (model.Check, error) {
	var found []model.Check
	for _, check := range p.Checks {
		if check.Name == name {
			found = append(found, check)
		}
	}
	if len(found) != 1 || len(found[0].Command) == 0 {
		return model.Check{}, fmt.Errorf("patch contract check %q must identify one baseline policy command", name)
	}
	return found[0], nil
}

func requirePatchChecks(contract *model.PatchContract, p model.Policy, results []verification.Result) error {
	for _, binding := range contract.Checks {
		check, err := patchCheck(p, binding.Check)
		if err != nil {
			return err
		}
		var found []verification.Result
		for _, result := range results {
			if result.Name == check.Name {
				found = append(found, result)
			}
		}
		if len(found) != 1 || !freshPatchCheckPassed(check, found[0]) {
			return fmt.Errorf("patch contract requirement %q needs one fresh passing result for check %q", binding.Requirement, check.Name)
		}
	}
	return nil
}

func freshPatchCheckPassed(check model.Check, result verification.Result) bool {
	finished := result.ExitCode != nil && *result.ExitCode == 0 && result.Error == ""
	return finished && result.Passed && result.ReusedFrom == "" && slices.Equal(check.Command, result.Command)
}

func patchContractAllows(p model.Policy, protected, allowed []string, change scopePath) error {
	permittedByPolicy := safePlanDocumentPath(change.name) && policy.AllowedPath(p, change.name)
	permittedByPlan := matchesPatchScope(allowed, change.name) && !matchesPatchScope(protected, change.name)
	if !permittedByPolicy || !permittedByPlan {
		return fmt.Errorf("patch contract prohibits path %q", change.name)
	}
	if !change.regular {
		return fmt.Errorf("patch contract prohibits Git mode %s → %s at %q (symlinks and submodule links require separate handling)", change.oldMode, change.newMode, change.name)
	}
	return nil
}

func matchesPatchScope(patterns []string, path string) bool {
	return slices.ContainsFunc(patterns, func(pattern string) bool { return policy.Match(pattern, path) })
}

func inspectContractDelta(ctx context.Context, repo, base, head string, p model.Policy, protected, allowed []string) ([]string, error) {
	if !flightObjectID(base) || !flightObjectID(head) {
		return nil, errors.New("patch contract requires full Git base and candidate IDs")
	}
	if _, err := flightGit(ctx, repo, head, "merge-base", "--is-ancestor", base, head); err != nil {
		return nil, errors.New("patch contract candidate must descend from its approved base")
	}
	changes, err := changedScopePaths(ctx, repo, model.LocalFinalization{Base: base, Commit: head})
	if err != nil {
		return nil, fmt.Errorf("patch contract cannot read committed changes: %w", err)
	}
	files := make([]string, 0, len(changes))
	for _, change := range changes {
		if err := patchContractAllows(p, protected, allowed, change); err != nil {
			return nil, err
		}
		files = append(files, change.name)
	}
	return files, nil
}

func contractTree(ctx context.Context, repo, head string) (string, error) {
	if !flightObjectID(head) {
		return "", errors.New("patch contract requires a full candidate commit ID")
	}
	raw, err := flightGit(ctx, repo, head, "rev-parse", "--verify", head+"^{tree}")
	tree := strings.TrimSpace(string(raw))
	if err != nil || !flightObjectID(tree) {
		return "", errors.New("patch contract candidate tree is unavailable")
	}
	return tree, nil
}

func patchReceiptIdentity(task model.ExecutionPlan, project model.Project, provenance model.Provenance) (patchContractReceipt, error) {
	if !patchApprovalMatches(task, project) || !patchProvenanceMatches(task, project, provenance) {
		return patchContractReceipt{}, errors.New("patch contract approval or verification identity is stale")
	}
	// Attempt IDs are journal provenance and do not participate in patch identity.
	provenance.AttemptIDs = nil
	return patchContractReceipt{Version: patchReceiptVersion, Candidate: provenance,
		ContractDigest: patchContractDigest(*task.Plan)}, nil
}

func patchContractDigest(plan model.PlanSpecification) string {
	return evidenceDigest([]any{plan.Approval.DocumentHash, plan.Approval.ConfigurationHash, plan.PatchContract})
}

func patchApprovalMatches(task model.ExecutionPlan, project model.Project) bool {
	approval, document := task.Plan.Approval, task.PlanDocument
	if approval == nil || document == nil || project.PolicyHash == "" {
		return false
	}
	sameDocument := approval.DocumentHash != "" && approval.DocumentHash == document.ApprovedHash && document.Hash == document.ApprovedHash
	sameBase := approval.PatchBase == task.Base && flightObjectID(task.Base)
	return sameDocument && sameBase && approval.PlanVersion == task.PlanVersion && document.PolicyHash == project.PolicyHash
}

func patchProvenanceMatches(task model.ExecutionPlan, project model.Project, proof model.Provenance) bool {
	want := evidenceRevision{task.ID, proof.Head, task.Base, project.PolicyHash, task.PlanVersion}
	got := evidenceRevision{proof.Task, proof.Head, proof.Base, proof.PolicyHash, proof.PlanVersion}
	return want == got && flightObjectID(proof.Head) && proof.VerificationID != "" && proof.VerificationID == task.VerificationID
}
