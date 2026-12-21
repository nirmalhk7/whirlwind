package workflow

import (
	"context"
	"errors"
	"path/filepath"

	ctxengine "whirlwind/internal/context"
	"whirlwind/internal/execution"
	"whirlwind/internal/model"
	"whirlwind/internal/provider"
)

func (a *agentRun) prepareInspectionContext() error {
	if a.input.Role != "review" || !a.input.ReadOnly {
		return errors.New("finding inspection requires a read-only Reviewer")
	}
	// Configured candidate review hooks still run on the primary Reviewer.
	a.input.AgentHooks = model.AgentHookChecks{}
	if err := a.loadProviders(); err != nil {
		return err
	}
	a.index.Commit = a.task.ReviewedCommit
	pack, err := a.index.Pack(ctxengine.PackRequest{
		Required: a.input.Prompt, Role: a.input.Role, PolicyHash: a.project.PolicyHash,
		MaxInputTokens: a.project.Policy.ContextInputTokens,
	})
	if err != nil {
		return err
	}
	a.input.Prompt = pack.Prompt
	return a.saveContextPack(a.task.ID+":"+a.input.OperationID+":"+pack.ID, pack, nil)
}

func (a *agentAttempt) adapterPolicy() model.Policy {
	rules := a.project.Policy
	if a.input.Purpose == findingInspectionPurpose {
		rules.Sandbox = inspectionSandboxPolicy(rules.Sandbox)
		rules.Checks, rules.RiskRules = nil, nil
	}
	return rules
}

func (a *agentAttempt) checkHook() func(context.Context, string) (provider.CheckResult, error) {
	if a.input.Purpose == findingInspectionPurpose {
		return nil
	}
	return a.runCheck
}

func (a *agentAttempt) manifestCheckIDs() []string {
	if a.input.Purpose == findingInspectionPurpose {
		return nil
	}
	return capabilityCheckIDs(a.project.Policy)
}

func inspectionSandboxPolicy(policy *model.SandboxPolicy) *model.SandboxPolicy {
	if policy == nil {
		return nil
	}
	restricted := *policy
	restricted.ReadRoots = nil
	return &restricted
}

func (a *agentRun) scopedExecutionProfile(policy *model.SandboxPolicy, command []string) (execution.Profile, error) {
	if a.input.Purpose != findingInspectionPurpose {
		return execution.ForProvider(a.input.CWD, a.input.ReadOnly, a.project.PolicyHash, policy, command)
	}
	profile, err := execution.ForDetachedReadOnlyProvider(a.input.CWD, a.project.PolicyHash, inspectionSandboxPolicy(policy), command)
	if err != nil {
		return execution.Profile{}, err
	}
	return profile, validateInspectionRoots(profile.ReadRoots, a.project.Path, a.task.Worktree)
}

func validateInspectionRoots(roots []string, checkouts ...string) error {
	for _, checkout := range checkouts {
		source, err := filepath.EvalSymlinks(checkout)
		if err != nil {
			return err
		}
		for _, root := range roots {
			if inspectionRootContains(root, source) || inspectionRootContains(source, root) {
				return errors.New("inspection provider dependency overlaps a repository checkout")
			}
		}
	}
	return nil
}

func inspectionRootContains(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && filepath.IsLocal(rel)
}
