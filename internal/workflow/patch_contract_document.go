package workflow

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

func writePatchContract(out *strings.Builder, contract *model.PatchContract) {
	if contract == nil {
		return
	}
	out.WriteString("\n## Patch contract\n\n- enforce\n")
	for _, path := range contract.ProtectedPaths {
		fmt.Fprintf(out, "- protect %s\n", path)
	}
	for _, check := range contract.Checks {
		fmt.Fprintf(out, "- check %s %s\n", check.Requirement, check.Check)
	}
}

func parsePatchContract(text string) (*model.PatchContract, error) {
	lines, err := documentList(text, false)
	if err != nil || lines[0] != "enforce" {
		return nil, errors.New("patch contract must start with a list item containing enforce")
	}
	contract := &model.PatchContract{}
	for _, line := range lines[1:] {
		if err := contractEntry(contract, line); err != nil {
			return nil, err
		}
	}
	return contract, nil
}

func validatePatchContract(project model.Project, plan model.PlanSpecification) error {
	for _, path := range plan.Where {
		if err := validateUnitPath(project.Policy, path); err != nil {
			return fmt.Errorf("patch contract Where path %q: %w", path, err)
		}
	}
	seen := map[string]bool{}
	for _, binding := range plan.PatchContract.Checks {
		if seen[binding.Requirement] || !slices.ContainsFunc(plan.Requirements, func(r model.Requirement) bool { return r.ID == binding.Requirement }) {
			return fmt.Errorf("patch contract requirement %q must exist and appear once", binding.Requirement)
		}
		seen[binding.Requirement] = true
		if _, err := patchCheck(project.Policy, binding.Check); err != nil {
			return err
		}
	}
	return nil
}

func contractEntry(contract *model.PatchContract, line string) error {
	action, value, _ := strings.Cut(line, " ")
	switch action {
	case "protect":
		if !safePlanDocumentPath(value) || filepath.Clean(value) != value {
			return fmt.Errorf("invalid protected path %q", value)
		}
		if _, err := filepath.Match(value, ""); err != nil {
			return fmt.Errorf("invalid protected path %q: %w", value, err)
		}
		contract.ProtectedPaths = append(contract.ProtectedPaths, value)
	case "check":
		ids := strings.Fields(value)
		if len(ids) != 2 {
			return errors.New("patch contract check needs a requirement ID and a configured check ID")
		}
		contract.Checks = append(contract.Checks, model.PatchRequirementCheck{Requirement: ids[0], Check: ids[1]})
	default:
		return fmt.Errorf("unknown patch contract entry %q", line)
	}
	return nil
}

type approvedPlanInput struct {
	task    *model.ExecutionPlan
	plan    *model.PlanSpecification
	project model.Project
	version int
	hash    string
}

func (e *Engine) freezeApproval(ctx context.Context, input approvedPlanInput) ([]store.Change, error) {
	base, err := e.approvedPatchBase(ctx, input)
	if err != nil {
		return nil, err
	}
	references, guards, err := e.approvalConfiguration(ctx, input.task.ProjectID)
	if err != nil {
		return nil, err
	}
	if input.project.ManagedPolicy && references[0].Version != input.version {
		return nil, store.ErrConflict
	}
	input.plan.Approval = &model.PlanApproval{PatchBase: base, DocumentHash: input.hash, PlanVersion: input.task.PlanVersion,
		References: references, ConfigurationHash: evidenceDigest(references)}
	return guards, nil
}

func (e *Engine) approvedPatchBase(ctx context.Context, input approvedPlanInput) (string, error) {
	if input.plan.PatchContract == nil {
		return "", nil
	}
	if input.task.IdeaID == "" {
		return "", errors.New("patch contracts require the scoped idea-plan delivery workflow")
	}
	if err := validatePatchContract(input.project, *input.plan); err != nil {
		return "", err
	}
	return e.base(ctx, input.project)
}

func readDocumentChecks(plan *model.PlanSpecification, sections map[string]string) error {
	var err error
	if contract, present := sections["patch contract"]; present {
		plan.PatchContract, err = parsePatchContract(contract)
		if err != nil {
			return err
		}
	}
	plan.Checks, err = parseDocumentJSONList[model.Check](sections["checks"])
	return err
}
