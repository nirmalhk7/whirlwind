package execution

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"whirlwind/internal/model"
	"whirlwind/internal/process"
)

func (execution agentHookExecution) runCoding(ctx context.Context, phase string, checks []model.Check) error {
	if len(checks) == 0 {
		return nil
	}
	err := execution.runCodingChecks(ctx, phase, checks)
	if execution.observe != nil {
		execution.observe(phase, err)
	}
	return err
}

func (execution agentHookExecution) runCodingChecks(ctx context.Context, phase string, checks []model.Check) error {
	agent := execution.profile
	if agent.ReadOnly {
		return fmt.Errorf("%s requires a writable coding worktree", phase)
	}
	policy := model.SandboxPolicy{AllowedDomains: execution.policy.VerificationAllowedDomains}
	if execution.policy.Sandbox != nil {
		policy.ReadRoots = execution.policy.Sandbox.ReadRoots
	}
	profile, err := ForPolicy(agent.CWD, false, agent.PolicyHash, &policy)
	if err != nil {
		return err
	}
	profile.Launcher = agent.Launcher
	profile.AllowedPaths = []string{"**"}
	profile.ProtectedFiles = agent.ProtectedFiles
	prepared, err := prepareAgentHookChecks(checks)
	if err != nil {
		return err
	}
	for i, check := range prepared {
		checkProfile := profile
		command := checks[i].Command
		if len(command) > 1 && filepath.Base(command[0]) == "npm" && command[1] == "install" &&
			!slices.Contains(profile.Domains, "registry.npmjs.org") {
			checkProfile.Domains = append(slices.Clone(profile.Domains), "registry.npmjs.org")
		}
		if err := runCodingCheck(ctx, checkProfile, phase, check); err != nil {
			return err
		}
	}
	return nil
}

func runCodingCheck(ctx context.Context, profile Profile, phase string, check model.Check) error {
	timeout := 5 * time.Minute
	if check.TimeoutSeconds > 0 {
		timeout = time.Duration(check.TimeoutSeconds) * time.Second
	}
	checkCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd, err := Command(checkCtx, check.Command, profile)
	if err != nil {
		return fmt.Errorf("%s check %q: %w", phase, check.Name, err)
	}
	for name, value := range check.Environment {
		cmd.Env = append(cmd.Env, name+"="+value)
	}
	var output codingHookOutput
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := process.Run(cmd); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var exit *exec.ExitError
		if !errors.Is(err, process.ErrCleanup) && (errors.As(err, &exit) || checkCtx.Err() != nil) {
			return &hookFailure{
				event: phase,
				diagnostics: fmt.Sprintf("%s (%s) in %s: %v\n%s", check.Name, strings.Join(check.Command, " "),
					profile.CWD, errors.Join(checkCtx.Err(), err), strings.TrimSpace(output.text)),
			}
		}
		return fmt.Errorf("%s check %q: %w", phase, check.Name, err)
	}
	return nil
}

type codingHookOutput struct{ text string }

func (out *codingHookOutput) Write(p []byte) (int, error) {
	const limit = 16 << 10
	out.text += string(p[max(0, len(p)-limit):])
	out.text = out.text[max(0, len(out.text)-limit):]
	return len(p), nil
}
