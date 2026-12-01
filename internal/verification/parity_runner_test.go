package verification

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const (
	runnerPrintfBinary         = "/usr/bin/printf"
	runnerFixtureCommandBudget = 30
	runnerTimeoutMarker        = "timeout fixture reached payload"
)

func TestParityRunnerIndependentSubprocessPreservesCommandsAndReportsEveryOutcome(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("native macOS runner acceptance requires macOS")
	}
	_, source, _, _ := runtime.Caller(0)
	repoRoot := filepath.Clean(filepath.Join(filepath.Dir(source), "..", ".."))
	binary := filepath.Join(t.TempDir(), "whirlwind-verify")
	buildCtx, finishBuild := context.WithTimeout(t.Context(), 3*time.Minute)
	defer finishBuild()
	build := exec.CommandContext(buildCtx, "go", "build", "-o", binary, "./cmd/whirlwind-verify")
	build.Dir = repoRoot
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build independent verifier (build context: %v): %v\n%s", buildCtx.Err(), err, output)
	}
	finishBuild()
	project := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		c := exec.Command("git", append([]string{"-C", project}, args...)...)
		c.Env = append(os.Environ(), "GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com", "GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com")
		raw, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, raw)
		}
		return strings.TrimSpace(string(raw))
	}
	git("init", "-b", "fixture")
	requireVerificationSuccess(t, os.WriteFile(filepath.Join(project, "source.txt"), []byte("frozen candidate\n"), 0600))
	git("add", ".")
	git("commit", "-m", "candidate")
	head, tree := git("rev-parse", "HEAD"), git("rev-parse", "HEAD^{tree}")
	root := t.TempDir()
	requireVerificationSuccess(t, os.Chmod(root, 0700))
	// Approved deadlines cover sandbox launch in production. Give the fast
	// outcomes room for fixture startup and require evidence that the timeout
	// case reached its deliberately long-running payload.
	manifest := map[string]any{"version": 1, "job_id": "verification-job", "plan_id": "plan", "plan_version": 2, "plan_hash": "approved-bytes", "configuration_hash": "approved-config", "candidate_commit": head, "candidate_tree": tree, "base_commit": head, "repository": project, "root": root, "launcher": filepath.Join(repoRoot, "bridges", "nono", "launch.mjs"), "commands": []map[string]any{
		{"name": "failure", "command": []string{"/bin/sh", "-c", "printf failure >&2; exit 7"}, "timeout_seconds": runnerFixtureCommandBudget},
		{"name": "independent", "command": []string{runnerPrintfBinary, "%s\n", "literal;$(must-not-execute)"}, "timeout_seconds": runnerFixtureCommandBudget},
		{"name": "blocked", "command": []string{"/usr/bin/touch", "source.txt"}, "depends_on": []string{"failure"}, "timeout_seconds": runnerFixtureCommandBudget},
		{"name": "missing", "command": []string{"whirlwind-missing-tool"}, "timeout_seconds": runnerFixtureCommandBudget},
		{"name": "timeout", "command": []string{"/bin/sh", "-c", "printf '%s\\n' \"$1\"; exec /bin/sleep 60", "timeout-fixture", runnerTimeoutMarker}, "timeout_seconds": 10},
		{"name": "malformed-sarif", "command": []string{runnerPrintfBinary, "%s", "{}"}, "timeout_seconds": runnerFixtureCommandBudget, "report_format": "sarif"},
		{"name": "valid-sarif", "command": []string{runnerPrintfBinary, "%s", `{"version":"2.1.0","runs":[{"tool":{"driver":{"name":"approved-scanner"}},"invocations":[{"executionSuccessful":true}],"results":[]}]}`}, "timeout_seconds": runnerFixtureCommandBudget, "report_format": "sarif"},
		{"name": "incomplete-tests", "command": []string{runnerPrintfBinary, "%s", `{"Action":"run","Package":"example","Test":"TestResult"}`}, "timeout_seconds": runnerFixtureCommandBudget, "report_format": "go-test-json"},
		{"name": "malformed-diagnostic", "command": []string{runnerPrintfBinary, "%s", `{"version":"2.1.0","runs":[{"tool":{"driver":{"name":"approved-scanner"}},"invocations":[{"executionSuccessful":true,"toolExecutionNotifications":[{"level":"note","message":null}]}],"results":[]}]}`}, "timeout_seconds": runnerFixtureCommandBudget, "report_format": "sarif"},
	}}
	raw, _ := json.Marshal(manifest)
	runCtx, finishRun := context.WithTimeout(t.Context(), 5*time.Minute)
	defer finishRun()
	command := exec.CommandContext(runCtx, binary)
	command.Stdin = bytes.NewReader(raw)
	command.Env = []string{"PATH=" + os.Getenv("PATH"), "DATABASE_URL=ambient-secret-must-not-arrive", "HOME=" + t.TempDir()}
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("run independent verifier (run context: %v): %v\n%s", runCtx.Err(), err, output)
	}
	reportBytes, err := os.ReadFile(filepath.Join(root, "report.json"))
	requireVerificationSuccess(t, err)
	assertIndependentRunnerOutcomes(t, reportBytes)
	if git("status", "--porcelain") != "" {
		t.Fatal("runner changed original repository")
	}
	// An identical retry reuses the command journal instead of rerunning effects.
	retry := exec.CommandContext(runCtx, binary)
	retry.Stdin = bytes.NewReader(raw)
	retry.Env = command.Env
	if output, err := retry.CombinedOutput(); err != nil {
		t.Fatalf("journal reconstruction failed: %v %s", err, output)
	}
	again, err := os.ReadFile(filepath.Join(root, "report.json"))
	if err != nil || !bytes.Equal(reportBytes, again) {
		t.Fatalf("completed journal replay changed report: %v", err)
	}
}

func assertIndependentRunnerOutcomes(t *testing.T, reportBytes []byte) {
	t.Helper()
	var report struct {
		Passed  bool `json:"passed"`
		Results []struct {
			Name       string
			Status     string
			StdoutPath string `json:"stdout_path"`
			StderrPath string `json:"stderr_path"`
			Command    []string
			ExitCode   *int `json:"exit_code"`
			Error      string
		}
	}
	requireVerificationSuccess(t, json.Unmarshal(reportBytes, &report))
	if report.Passed || len(report.Results) != 9 {
		t.Fatalf("incomplete failure report: %s", reportBytes)
	}
	want := []string{"fail", "pass", "error", "error", "timeout", "error", "pass", "error", "error"}
	for index, result := range report.Results {
		if result.Status != want[index] {
			t.Fatalf("command %s status %s want %s; report=%s", result.Name, result.Status, want[index], reportBytes)
		}
		if result.StdoutPath == "" || result.StderrPath == "" {
			t.Fatalf("missing durable streams: %+v", result)
		}
	}
	if code := report.Results[0].ExitCode; code == nil || *code != 7 {
		t.Fatalf("real failure exit code lost: %s", reportBytes)
	}
	missing := report.Results[3]
	if missing.ExitCode != nil || !strings.Contains(missing.Error, "whirlwind-missing-tool") {
		t.Fatalf("missing executable did not retain the launch error: %s", reportBytes)
	}
	timeout := report.Results[4]
	started, err := os.ReadFile(timeout.StdoutPath)
	if err != nil || string(started) != runnerTimeoutMarker+"\n" {
		t.Fatalf("timeout fixture expired before its payload reached readiness: stdout=%q, read error=%v, report=%s", started, err, reportBytes)
	}
	diagnostic := report.Results[8]
	assertMalformedDiagnosticOutcome(t, diagnostic.ExitCode, diagnostic.Error, diagnostic.StdoutPath)
	stdout, err := os.ReadFile(report.Results[1].StdoutPath)
	if err != nil || string(stdout) != "literal;$(must-not-execute)\n" {
		t.Fatalf("argv rewritten/interpreted: %q %v", stdout, err)
	}
	stderr, err := os.ReadFile(report.Results[0].StderrPath)
	if err != nil || !strings.Contains(string(stderr), "failure") {
		t.Fatalf("stderr lost: %q %v", stderr, err)
	}
}

func assertMalformedDiagnosticOutcome(t *testing.T, exitCode *int, message, stdoutPath string) {
	t.Helper()
	if exitCode == nil || *exitCode != 0 || message == "" {
		t.Fatalf("malformed diagnostics need exit zero and an evidence error: exit=%v error=%q", exitCode, message)
	}
	rawDiagnostic, err := os.ReadFile(stdoutPath)
	if err != nil || !strings.Contains(string(rawDiagnostic), `"message":null`) {
		t.Fatalf("malformed diagnostic raw evidence was not retained: %q %v", rawDiagnostic, err)
	}
}
