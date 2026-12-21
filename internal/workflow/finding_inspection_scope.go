package workflow

import (
	"context"
	"errors"
	"os"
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
		source, err := canonicalPath(checkout)
		if err != nil {
			return err
		}
		for _, root := range roots {
			dependency, err := canonicalPath(root)
			if err != nil {
				return err
			}
			if err := rejectInspectionRootOverlap(dependency, source); err != nil {
				return err
			}
		}
	}
	return nil
}

func rejectInspectionRootOverlap(dependency, source string) error {
	for _, pair := range [][2]string{{dependency, source}, {source, dependency}} {
		overlap, err := inspectionRootContains(pair[0], pair[1])
		if err != nil {
			return err
		}
		if overlap {
			return errors.New("inspection provider dependency overlaps a repository checkout")
		}
	}
	return nil
}

func inspectionRootContains(root, path string) (bool, error) {
	rootInfo, err := os.Stat(root)
	if err != nil {
		return false, err
	}
	// Compare filesystem identity so directory aliases and case-insensitive
	// volumes do not depend on how a path happens to be spelled.
	for current := path; ; current = filepath.Dir(current) {
		info, err := os.Stat(current)
		if err != nil {
			return false, err
		}
		if os.SameFile(rootInfo, info) {
			return true, nil
		}
		if filepath.Dir(current) == current {
			return false, nil
		}
	}
}
