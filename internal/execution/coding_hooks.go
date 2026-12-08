package execution

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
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
	prepared, err := prepareAgentHookChecks(checks)
	if err != nil {
		return err
	}
	for i, check := range prepared {
		command := checks[i].Command
		var err error
		if len(command) > 1 && filepath.Base(command[0]) == "qlty" && (command[1] == "check" || command[1] == "smells") {
			err = execution.runCodingQlty(ctx, agent.CWD, phase, check)
		} else {
			err = runCodingCheck(ctx, agent.CWD, phase, check, nil)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (execution agentHookExecution) runCodingQlty(ctx context.Context, cwd string, phase string, check model.Check) (result error) {
	root, err := os.MkdirTemp("", "whirlwind-coding-qlty-")
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, os.RemoveAll(root)) }()
	snapshot := filepath.Join(root, "source")
	if _, err := freezeHookSnapshot(ctx, cwd, snapshot); err != nil {
		return fmt.Errorf("freeze %s Qlty source: %w", phase, err)
	}
	snapshot, err = filepath.EvalSymlinks(snapshot)
	if err != nil {
		return err
	}
	if !slices.Contains(check.Command, "--sarif") {
		check.Command = append(slices.Clone(check.Command[:2]), append([]string{"--sarif"}, check.Command[2:]...)...)
	}
	home, temp := filepath.Join(root, "home"), filepath.Join(root, "tmp")
	for _, dir := range []string{home, temp} {
		if err := os.Mkdir(dir, 0700); err != nil {
			return err
		}
	}
	var sarif codingHookSARIF
	runErr := runCodingCheck(ctx, snapshot, phase, check, &sarif, "HOME="+home, "TMPDIR="+temp)
	if execution.saveQlty == nil {
		return runErr
	}
	if sarif.data.Len() == 0 && runErr != nil {
		return runErr
	}
	if err := execution.saveQlty(ctx, phase, check.Name, sarif.data.Bytes()); err != nil {
		return fmt.Errorf("save %s Qlty findings: %w", phase, err)
	}
	return runErr
}

func runCodingCheck(ctx context.Context, cwd string, phase string, check model.Check, stdout io.Writer, runtimeEnv ...string) error {
	timeout := 5 * time.Minute
	if check.TimeoutSeconds > 0 {
		timeout = time.Duration(check.TimeoutSeconds) * time.Second
	}
	checkCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := process.Command(checkCtx, check.Command[0], check.Command[1:]...)
	cmd.Dir = cwd
	cmd.Env = append(filteredEnvironment(cmd.Env, Profile{}), runtimeEnv...)
	for name, value := range check.Environment {
		cmd.Env = append(cmd.Env, name+"="+value)
	}
	var output codingHookOutput
	cmd.Stdout, cmd.Stderr = &output, &output
	if stdout != nil {
		cmd.Stdout = stdout
	}
	if err := process.Run(cmd); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var exit *exec.ExitError
		if !errors.Is(err, process.ErrCleanup) && (errors.As(err, &exit) || checkCtx.Err() != nil) {
			return &hookFailure{
				event: phase,
				diagnostics: fmt.Sprintf("%s (%s) in %s: %v\n%s", check.Name, strings.Join(check.Command, " "),
					cwd, errors.Join(checkCtx.Err(), err), strings.TrimSpace(output.text)),
			}
		}
		return fmt.Errorf("%s check %q: %w", phase, check.Name, err)
	}
	return nil
}

type codingHookSARIF struct{ data bytes.Buffer }

func (out *codingHookSARIF) Write(p []byte) (int, error) {
	const limit = 16 << 20
	if len(p) > limit-out.data.Len() {
		return 0, errors.New("coding hook SARIF exceeds 16 MiB")
	}
	return out.data.Write(p)
}

type codingHookOutput struct{ text string }

func (out *codingHookOutput) Write(p []byte) (int, error) {
	const limit = 16 << 10
	out.text += string(p[max(0, len(p)-limit):])
	out.text = out.text[max(0, len(out.text)-limit):]
	return len(p), nil
}
