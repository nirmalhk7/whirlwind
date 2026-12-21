package execution

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"whirlwind/internal/model"
	"whirlwind/internal/process"
)

func TestQltyHookStagingPreservesFilesAndCleansOwnedScratch(t *testing.T) {
	for _, outcome := range []string{"success", "failure", "cancelled"} {
		t.Run(outcome, func(t *testing.T) { assertQltyStagingCleanup(t, outcome) })
	}
}

const stagingSARIF = `{"version":"2.1.0","runs":[{"tool":{"driver":{"name":"Qlty"}},"results":[]}]}`

func assertQltyStagingCleanup(t *testing.T, outcome string) {
	t.Helper()
	cwd, home, scratch, registry := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("TMPDIR", scratch)
	t.Setenv("WHIRLWIND_PROCESS_REGISTRY", registry)

	stagingGit(t, cwd, "init", "-q")
	writeQltyStagingFile(t, filepath.Join(cwd, ".gitignore"), "ignored\n", 0600)
	writeQltyStagingFile(t, filepath.Join(cwd, "tracked"), "initial\n", 0750)
	writeQltyStagingFile(t, filepath.Join(cwd, "deleted"), "initial\n", 0600)
	stagingGit(t, cwd, "add", ".")
	stagingGit(t, cwd, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.org", "commit", "-qm", "initial")
	if err := os.Remove(filepath.Join(cwd, "deleted")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("tracked", filepath.Join(cwd, "link")); err != nil {
		t.Fatal(err)
	}

	sibling, err := process.NewTemporary("whirlwind-coding-qlty-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := sibling.Remove(); err != nil {
			t.Error(err)
		}
	})
	protected := map[string]string{
		filepath.Join(cwd, "tracked"):                 "modified\n",
		filepath.Join(cwd, "ignored"):                 "ignored bytes\n",
		filepath.Join(cwd, "large"):                   strings.Repeat("123456789\n", 8000) + "tail\n",
		filepath.Join(cwd, ".qlty", "keep"):           "checkout bytes\n",
		filepath.Join(home, ".qlty", "keep"):          "home bytes\n",
		filepath.Join(scratch, "preexisting", "keep"): "scratch bytes\n",
		filepath.Join(sibling.Path, ".qlty", "keep"):  "sibling bytes\n",
	}
	before := make(map[string]os.FileInfo)
	for path, content := range protected {
		writeQltyStagingFile(t, path, content, 0750)
		before[path], err = os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
	}
	status := stagingGit(t, cwd, "status", "--porcelain=v1", "-z")
	executable := filepath.Join(t.TempDir(), "qlty")
	script := `#!/bin/sh
set -eu
test "$1" = check
test "$2" = --sarif
test -x tracked
test "$(cat tracked)" = modified
test "$(readlink link)" = tracked
test "$(wc -l < large | tr -d ' ')" = 8001
test "$(tail -n 1 large)" = tail
test ! -e ignored
test ! -e deleted
test "$(git diff --name-only -- tracked)" = tracked
test "$(cat .qlty/keep)" = 'checkout bytes'
test ! -e "$HOME/.qlty/keep"
mkdir -p "$HOME/.qlty"
touch .qlty/generated "$HOME/.qlty/generated" "$TMPDIR/generated"
`
	if outcome == "cancelled" {
		script += "touch \"$TMPDIR/ready\"\nexec /bin/sleep 20\n"
	} else {
		script += fmt.Sprintf("printf '%%s\\n' '%s'\n", stagingSARIF)
		if outcome == "failure" {
			script += "exit 1\n"
		}
	}
	writeQltyStagingFile(t, executable, script, 0700)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ready := make(chan error, 1)
	if outcome == "cancelled" {
		go func() {
			ready <- waitForQltyStaging(ctx, scratch)
			cancel()
		}()
	}
	checks := model.AgentHookChecks{After: []model.Check{{Name: "quality", Command: []string{executable, "check"}}}}
	profile := Profile{CWD: cwd, Launcher: testNonoLauncher}
	var rounds, commits, evidence int
	_, runErr := RunAgentHooks(ctx, profile, model.Policy{}, model.AgentHookChecks{}, checks,
		func(context.Context, string) (string, func(context.Context) error, error) {
			rounds++
			return "", func(context.Context) error { commits++; return nil }, nil
		}, nil,
		func(_ context.Context, phase, name string, sarif []byte) error {
			evidence++
			if phase != "post_coding" || name != "quality" || string(sarif) != stagingSARIF+"\n" {
				return fmt.Errorf("unexpected evidence: %s %s %q", phase, name, sarif)
			}
			return nil
		})
	switch outcome {
	case "success":
		if runErr != nil || rounds != 1 || commits != 1 || evidence != 1 {
			t.Errorf("success: rounds=%d commits=%d evidence=%d error=%v", rounds, commits, evidence, runErr)
		}
	case "failure":
		var failure *hookFailure
		if !errors.Is(runErr, ErrAgentHookBlocked) || !errors.As(runErr, &failure) || rounds != 4 || commits != 0 || evidence != 4 {
			t.Errorf("failure: rounds=%d commits=%d evidence=%d error=%v", rounds, commits, evidence, runErr)
		}
	case "cancelled":
		cancel()
		if err := <-ready; err != nil {
			t.Error(err)
		}
		if !errors.Is(runErr, context.Canceled) || rounds != 1 || commits != 0 || evidence != 0 {
			t.Errorf("cancellation: rounds=%d commits=%d evidence=%d error=%v", rounds, commits, evidence, runErr)
		}
	}

	if after := stagingGit(t, cwd, "status", "--porcelain=v1", "-z"); after != status {
		t.Errorf("worktree status changed: %q -> %q", status, after)
	}
	if target, err := os.Readlink(filepath.Join(cwd, "link")); err != nil || target != "tracked" {
		t.Errorf("worktree symlink changed: %q, %v", target, err)
	}
	for path, want := range protected {
		got, err := os.ReadFile(path)
		if err != nil || string(got) != want {
			t.Errorf("protected file %s: %q, %v", path, got, err)
			continue
		}
		info, err := os.Stat(path)
		old := before[path]
		if err != nil || !os.SameFile(old, info) || old.Mode() != info.Mode() || !old.ModTime().Equal(info.ModTime()) {
			t.Errorf("protected file metadata changed for %s: %v", path, err)
		}
	}
	assertQltyStagingNames(t, filepath.Join(cwd, ".qlty"), "keep")
	assertQltyStagingNames(t, filepath.Join(home, ".qlty"), "keep")
	assertQltyStagingNames(t, filepath.Join(sibling.Path, ".qlty"), "keep")
	assertQltyStagingNames(t, scratch, "preexisting,"+filepath.Base(sibling.Path))
	assertQltyStagingNames(t, filepath.Join(registry, "temporary"), "last-cleanup,"+filepath.Base(sibling.Path)+".active")
}

func waitForQltyStaging(ctx context.Context, scratch string) error {
	deadline := time.NewTimer(10 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return errors.New("Qlty fixture did not reach the cancellation checkpoint")
		case <-ticker.C:
			paths, err := filepath.Glob(filepath.Join(scratch, "whirlwind-coding-qlty-*", "tmp", "ready"))
			if err != nil || len(paths) != 0 {
				return err
			}
		}
	}
}

func assertQltyStagingNames(t *testing.T, path, want string) {
	t.Helper()
	entries, err := os.ReadDir(path)
	if err != nil {
		t.Error(err)
		return
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	if got := strings.Join(names, ","); got != want {
		t.Errorf("%s contains %q, want %q", path, got, want)
	}
}

func stagingGit(t *testing.T, cwd string, args ...string) string {
	t.Helper()
	output, err := hookGit(t.Context(), cwd, args...)
	if err != nil {
		t.Fatal(err)
	}
	return output
}

func writeQltyStagingFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}
