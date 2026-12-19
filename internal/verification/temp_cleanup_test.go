package verification

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"whirlwind/internal/process"

	"whirlwind/internal/model"
)

func TestTemporaryCheckRuntimeReleased(t *testing.T) {
	installVerificationOpenShell(t)
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	result := Run(t.Context(), t.TempDir(), []model.Check{{Name: "pass", Command: []string{"sh", "-c", "exit 0"}}})
	if !result.Passed {
		t.Fatalf("%+v", result)
	}
	if files, err := filepath.Glob(filepath.Join(tmp, "whirlwind-check-runtime-*")); err != nil || len(files) > 0 {
		t.Fatalf("left %v: %v", files, err)
	}
}

func TestCheckReportsFailedSandboxCleanup(t *testing.T) {
	registry := t.TempDir()
	t.Setenv("WHIRLWIND_PROCESS_REGISTRY", registry)
	t.Setenv("TMPDIR", t.TempDir())
	fake := filepath.Join(t.TempDir(), "nono")
	marker := filepath.Join(t.TempDir(), "path")
	script := "#!/bin/sh\nif [ \"$1\" = --version ]; then echo 'nono 0.81.0'; exit 0; fi\n" +
		"mkdir \"$TMPDIR/locked\" && touch \"$TMPDIR/locked/data\" && chmod 0500 \"$TMPDIR/locked\" && echo \"$TMPDIR/locked\" > " + strconv.Quote(marker) + "\n"
	if err := os.WriteFile(fake, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WHIRLWIND_NONO_CLI", fake)
	t.Setenv("WHIRLWIND_EXECUTION_LAUNCHER", "")
	result := Run(t.Context(), t.TempDir(), []model.Check{{Name: "pass", Command: []string{"sh", "-c", "exit 0"}}})
	locked, err := os.ReadFile(marker)
	if err != nil {
		t.Fatalf("fixture failed: %v %+v", err, result)
	}
	if err = os.Chmod(strings.TrimSpace(string(locked)), 0700); err != nil {
		t.Fatal(err)
	}
	process.RetryTemporary(registry)
	if result.Passed || result.Results[0].Runtime.CleanupVerified || !strings.Contains(result.Results[0].Error, "permission denied") {
		t.Fatalf("cleanup failure was lost: %+v", result)
	}
}
