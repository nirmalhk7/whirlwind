package execution

import (
	"bufio"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"whirlwind/internal/process"
)

func TestKilledNonoRemovesPrivateHome(t *testing.T) {
	t.Setenv("WHIRLWIND_PROCESS_REGISTRY", t.TempDir())
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	cwd := t.TempDir()
	command := []string{"node", "-e", "console.log(process.env.HOME); setInterval(()=>{},1000)"}
	profile, err := ForProvider(cwd, true, "", nil, command)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd, err := Command(ctx, command, profile)
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = process.Start(cmd); err != nil {
		t.Fatal(err)
	}
	line := bufio.NewScanner(out)
	ready := line.Scan()
	home := line.Text()
	cancel()
	if err = process.Wait(cmd); err == nil || !ready || filepath.Base(home) != "home" {
		t.Fatalf("failed to exercise forced shutdown %q %v", home, err)
	}
	if _, err = os.Lstat(home); !os.IsNotExist(err) {
		t.Fatalf("sandbox home survived: %s (%v)", home, err)
	}
}

func TestNonoCleanupPreservesSuppliedRuntime(t *testing.T) {
	t.Setenv("WHIRLWIND_PROCESS_REGISTRY", t.TempDir())
	cmdline := []string{"node", "-e", "console.log(process.env.HOME)"}
	profile, err := ForProvider(t.TempDir(), true, "", nil, cmdline)
	if err != nil {
		t.Fatal(err)
	}
	profile.RuntimeDir = t.TempDir()
	marker := filepath.Join(profile.RuntimeDir, "keep")
	if err = os.WriteFile(marker, []byte("saved"), 0600); err != nil {
		t.Fatal(err)
	}
	cmd, err := Command(t.Context(), cmdline, profile)
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err = process.Run(cmd); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(marker); err != nil || string(data) != "saved" {
		t.Fatalf("runtime changed: %s %v", data, err)
	}
}

// Let the supervisor account for the sandbox's contents before removing them.
func TestNonoLeavesCacheAccountingToParent(t *testing.T) {
	t.Setenv("WHIRLWIND_PROCESS_REGISTRY", t.TempDir())
	cmdline := []string{"node", "-e", "const p=process.env.HOME+'/cache'; require('node:fs').writeFileSync(p, 'payload');console.log(p)"}
	profile, err := ForProvider(t.TempDir(), true, "", nil, cmdline)
	if err != nil {
		t.Fatal(err)
	}
	cmd, err := Command(t.Context(), cmdline, profile)
	if err != nil {
		t.Fatal(err)
	}
	var output strings.Builder
	cmd.Stdout = &output
	cmd.Stderr = os.Stderr
	if err = process.Start(cmd); err != nil {
		t.Fatal(err)
	}
	defer process.Forget(cmd)
	if err = cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	path := strings.TrimSpace(output.String())
	if _, err = os.Stat(path); err != nil {
		t.Fatalf("launcher bypassed cache accounting: %v", err)
	}
	if err = process.Forget(cmd); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("cache survived verified cleanup: %v", err)
	}
}
