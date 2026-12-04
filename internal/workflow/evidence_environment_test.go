package workflow

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"whirlwind/internal/model"
	"whirlwind/internal/verification"
)

func TestIssueVerificationReuseTracksToolchainAndDeclaredEnvironment(t *testing.T) {
	e, task, repo := testEngine(t)
	t.Setenv("WHIRLWIND_EXECUTION_LAUNCHER", "")
	task.Worktree = repo

	const envName = "FIXTURE_TOOL_MODE"
	const originalValue = "inert-private-environment-v1"
	t.Setenv(envName, originalValue)
	const stamp = "fixture-toolchain.version"
	stampPath := filepath.Join(repo, stamp)
	tool := filepath.Join(t.TempDir(), "fixture-tool")
	requireWorkflowSuccess(t, os.WriteFile(filepath.Join(repo, ".git", "info", "exclude"), []byte("/"+stamp+"\n"), 0600))
	requireWorkflowSuccess(t, os.WriteFile(stampPath, []byte("toolchain-v1"), 0600))
	requireWorkflowSuccess(t, os.WriteFile(tool, []byte("inert-tool-v1"), 0700))
	check := model.Check{Name: "fixture", Command: []string{tool}, Reusable: true, FreshnessSeconds: 60, ReuseDependencyFiles: []string{stamp}}
	policy := model.Policy{Checks: []model.Check{check}, Sandbox: &model.SandboxPolicy{Environment: []string{envName}}}
	ctx := t.Context()

	verify := func(wantReuse string, beforePass func()) string {
		t.Helper()
		run, err := e.startVerification(ctx, model.Project{Policy: policy}, &task)
		requireWorkflowSuccess(t, err)
		calls := 0
		report, err := run.runIssueChecks(policy, policy.Checks, nil, func(check model.Check) (verification.Result, error) {
			calls++
			if beforePass != nil {
				beforePass()
			}
			return passEvidenceFixture(check)
		})
		requireWorkflowSuccess(t, err)
		if !report.Passed || len(report.Results) != 1 || report.Results[0].ReusedFrom != wantReuse || (calls == 0) != (wantReuse != "") {
			t.Fatalf("want reuse from %q with a passing result, got calls=%d report=%+v", wantReuse, calls, report)
		}
		requireWorkflowSuccess(t, run.finish(report, report, nil))
		return run.id
	}

	first := verify("", nil)
	verify(first, nil)
	t.Setenv(envName, "inert-private-environment-v2")
	changedEnv := verify("", nil)
	verify(changedEnv, nil)
	requireWorkflowSuccess(t, os.Unsetenv(envName))
	verify("", nil)
	verify("", nil)

	// Known empty is distinct from unknown. A changed value during a fresh
	// check preserves that check's result but cannot seed reusable evidence.
	t.Setenv(envName, "")
	verify("", func() { t.Setenv(envName, "inert-private-environment-v3") })
	stable := verify("", nil)
	verify(stable, nil)
	requireWorkflowSuccess(t, os.WriteFile(stampPath, []byte("toolchain-v2"), 0600))
	changedStamp := verify("", nil)
	verify(changedStamp, nil)
	requireWorkflowSuccess(t, os.WriteFile(tool, []byte("inert-tool-v2"), 0700))
	changedTool := verify("", nil)
	verify(changedTool, nil)

	cache, err := e.Store.List(ctx, "check_cache")
	requireWorkflowSuccess(t, err)
	if len(cache) != 5 {
		t.Fatalf("cache contains %d results, want 5", len(cache))
	}
	for _, row := range cache {
		if bytes.Contains(row.Data, []byte("inert-private-environment")) || bytes.Contains(row.Data, []byte("toolchain-v")) {
			t.Fatal("cache retained raw fixture values")
		}
	}
}

func TestIssueVerificationReuseSkipsUnverifiedRuntimeInputs(t *testing.T) {
	e, task, repo := testEngine(t)
	guestLauncher := filepath.Join(t.TempDir(), "bridges", "openshell", "launch.mjs")
	requireWorkflowSuccess(t, os.MkdirAll(filepath.Dir(guestLauncher), 0700))
	requireWorkflowSuccess(t, os.WriteFile(guestLauncher, []byte("inert"), 0600))
	t.Setenv("WHIRLWIND_EXECUTION_LAUNCHER", guestLauncher)
	task.Worktree = repo
	run, err := e.startVerification(t.Context(), model.Project{}, &task)
	requireWorkflowSuccess(t, err)
	check := model.Check{Name: "fixture", Command: []string{"/usr/bin/true"}, Reusable: true, FreshnessSeconds: 60}
	if _, ok := run.checkKey(model.Policy{}, check); ok {
		t.Fatal("host executable supplied evidence for the OpenShell guest")
	}

	t.Setenv("WHIRLWIND_EXECUTION_LAUNCHER", "")
	if _, ok := run.checkKey(model.Policy{}, check); !ok {
		t.Fatal("native fixture should be eligible for reuse")
	}
	check.Environment = map[string]string{"LANG": "inert-override"}
	if _, ok := run.checkKey(model.Policy{}, check); ok {
		t.Fatal("an unapplied issue-check environment override supplied evidence")
	}
}

func passEvidenceFixture(check model.Check) (verification.Result, error) {
	exit := 0
	return verification.Result{Name: check.Name, Command: check.Command, Passed: true, ExitCode: &exit, FinishedAt: time.Now().UTC().Format(time.RFC3339Nano)}, nil
}
