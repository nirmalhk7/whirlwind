package execution

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"whirlwind/internal/model"
)

const (
	npmReporterOption = "--reporters=default"
	testNonoLauncher  = "/repo/bridges/nono/launch.mjs"
)

func TestPreCodingNpmTestFailureReturnsBaselineOnlyWhenPaired(t *testing.T) {
	for _, tc := range []struct {
		name      string
		command   []string
		after     []string
		env       map[string]string
		afterEnv  map[string]string
		wantTyped bool
	}{
		{name: "npm test", command: []string{"npm", "test"}, after: []string{"npm", "test"}, wantTyped: true},
		{name: "npm run test", command: []string{"npm", "run", "test"}, after: []string{"npm", "run", "test"}, wantTyped: true},
		{name: "reporter override", command: []string{"npm", "run", "test", "--", npmReporterOption}, after: []string{"npm", "run", "test", "--", npmReporterOption}, env: map[string]string{"BROWSERSLIST_ROOT_PATH": "."}, afterEnv: map[string]string{"BROWSERSLIST_ROOT_PATH": "."}, wantTyped: true},
		{name: "unpaired", command: []string{"npm", "test"}, after: []string{"npm", "run", "test"}},
		{name: "different args", command: []string{"npm", "test"}, after: []string{"npm", "test", "--watch"}},
		{name: "different environment", command: []string{"npm", "test"}, after: []string{"npm", "test"}, env: map[string]string{"BROWSERSLIST_ROOT_PATH": "."}, afterEnv: map[string]string{"BROWSERSLIST_ROOT_PATH": "other"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cwd := t.TempDir()
			bin := filepath.Join(t.TempDir(), "npm")
			if err := os.WriteFile(bin, []byte("#!/bin/sh\nprintf 'baseline failure\\n' >&2\nexit 1\n"), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", filepath.Dir(bin)+string(os.PathListSeparator)+os.Getenv("PATH"))
			command := tc.command
			after := tc.after
			global := model.AgentHookChecks{}
			policy := model.Policy{CodingHooks: &model.AgentHookChecks{
				Before: []model.Check{{Name: "tests", Command: command, Environment: tc.env}},
				After:  []model.Check{{Name: "tests", Command: after, Environment: tc.afterEnv}},
			}}
			profile := Profile{CWD: cwd, Launcher: testNonoLauncher}
			err := RunCodingHookPhase(t.Context(), profile, policy, global, true)
			var baseline *CodingTestBaseline
			gotTyped := errors.As(err, &baseline)
			if gotTyped != tc.wantTyped {
				t.Fatalf("typed baseline = %v, want %v (err %v)", gotTyped, tc.wantTyped, err)
			}
			if err == nil || !strings.Contains(err.Error(), "baseline failure") {
				t.Fatalf("pre-coding failure diagnostics lost: %v", err)
			}
		})
	}
}

func TestPreCodingInstallFailureIsNotTestBaseline(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "npm")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho install-failed >&2\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	policy := model.Policy{CodingHooks: &model.AgentHookChecks{
		Before: []model.Check{{Name: "install", Command: []string{bin, "install"}}},
		After:  []model.Check{{Name: "install", Command: []string{bin, "install"}}},
	}}
	err := RunCodingHookPhase(t.Context(), Profile{CWD: t.TempDir(), Launcher: testNonoLauncher}, policy, model.AgentHookChecks{}, true)
	var baseline *CodingTestBaseline
	if errors.As(err, &baseline) {
		t.Fatalf("install failure was deferred as baseline: %v", err)
	}
}

func TestPreCodingTestFailureBeforeSetupCheckIsNotBaseline(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(t.TempDir(), "npm")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho test-failed >&2\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	policy := model.Policy{CodingHooks: &model.AgentHookChecks{
		Before: []model.Check{
			{Name: "tests", Command: []string{bin, "test"}},
			{Name: "setup", Command: []string{"/usr/bin/true"}},
		},
		After: []model.Check{{Name: "tests", Command: []string{bin, "test"}}},
	}}
	err := RunCodingHookPhase(t.Context(), Profile{CWD: dir, Launcher: testNonoLauncher}, policy, model.AgentHookChecks{}, true)
	var baseline *CodingTestBaseline
	if errors.As(err, &baseline) {
		t.Fatalf("test failure skipped required setup check: %v", err)
	}
}

func TestPreCodingNpmMissingScriptIsNotTestBaseline(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "npm")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho 'npm error Missing script: \"test\"' >&2\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	policy := model.Policy{CodingHooks: &model.AgentHookChecks{
		Before: []model.Check{{Name: "tests", Command: []string{bin, "run", "test"}}},
		After:  []model.Check{{Name: "tests", Command: []string{bin, "run", "test"}}},
	}}
	err := RunCodingHookPhase(t.Context(), Profile{CWD: t.TempDir(), Launcher: testNonoLauncher}, policy, model.AgentHookChecks{}, true)
	var baseline *CodingTestBaseline
	if errors.As(err, &baseline) {
		t.Fatalf("missing npm test script was treated as a baseline test failure: %v", err)
	}
}

func TestNpmTestRunnerTimeoutRetriesOnceDuringEachCodingPhase(t *testing.T) {
	for _, phase := range []string{"pre_coding", "post_coding"} {
		t.Run(phase, func(t *testing.T) { assertNpmRunnerTimeoutRetries(t, phase, "Test timed out in 5000ms") })
	}
}

func TestJestTestTimeoutRetriesOnce(t *testing.T) {
	assertNpmRunnerTimeoutRetries(t, "pre_coding", "Exceeded timeout of 5000 ms for a test.")
}

func assertNpmRunnerTimeoutRetries(t *testing.T, phase, runnerMessage string) {
	t.Helper()
	dir := t.TempDir()
	countFile := filepath.Join(dir, "count")
	script := "#!/bin/sh\nn=$(cat '" + countFile + "' 2>/dev/null || echo 0)\nn=$((n+1))\necho $n > '" + countFile + "'\nif [ \"$n\" = 1 ]; then echo '" + runnerMessage + "' >&2; exit 1; fi\nexit 0\n"
	cli := filepath.Join(dir, "npm-cli.js")
	if err := os.WriteFile(cli, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(cli, filepath.Join(dir, "npm")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	configured := model.Check{Name: "tests", Command: []string{"npm", "run", "test", "--", npmReporterOption}}
	prepared, err := prepareAgentHookChecks([]model.Check{configured})
	if err != nil {
		t.Fatal(err)
	}
	if err := runCodingCheckConfigured(t.Context(), dir, phase, prepared[0], configured.Command, nil); err != nil {
		t.Fatalf("test runner timeout retry did not pass: %v", err)
	}
	assertScriptCount(t, countFile, "2", "runner attempts")
}

func TestNpmHookProcessTimeoutDoesNotRetry(t *testing.T) {
	dir := t.TempDir()
	countFile := filepath.Join(dir, "count")
	bin := filepath.Join(dir, "npm")
	script := "#!/bin/sh\nn=$(cat '" + countFile + "' 2>/dev/null || echo 0)\necho $((n+1)) > '" + countFile + "'\necho 'Test timed out in 5000ms' >&2\nsleep 2\n"
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	check := model.Check{Name: "tests", Command: []string{bin, "test"}, TimeoutSeconds: 1}
	if err := runCodingCheck(t.Context(), dir, "pre_coding", check, nil); err == nil {
		t.Fatal("timed out hook process unexpectedly passed")
	}
	assertScriptCount(t, countFile, "1", "hook process attempts")
}

func assertScriptCount(t *testing.T, path, want, label string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(got)) != want {
		t.Fatalf("%s = %q, want %s", label, got, want)
	}
}
