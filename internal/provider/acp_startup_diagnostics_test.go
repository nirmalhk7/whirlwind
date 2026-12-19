package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"whirlwind/internal/model"
)

const (
	metadataExitArgument = "whirlwind-metadata-exit"
	metadataReadyMarker  = "whirlwind-initialize-received"
	metadataExitMarker   = "whirlwind-exit-requested"
)

func TestACPMetadataEarlyExitHasSelectedProfileGuidance(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("native ACP metadata execution requires macOS")
	}
	for _, tc := range []struct{ profile, guidance, credential string }{
		{"codex", "codex-acp", "CODEX_API_KEY"},
		{"claude", "claude-agent-acp", "CLAUDE_CODE_OAUTH_TOKEN"},
		{"cursor", "agent login", "CURSOR_API_KEY"},
	} {
		t.Run(tc.profile, func(t *testing.T) {
			installProtocolOpenShell(t)
			executable, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			p := model.Provider{ID: "metadata-" + tc.profile, Kind: "acp", ACPProfile: tc.profile, Command: []string{executable, "-test.run=^TestACPMetadataEarlyExitHelper$", "--", metadataExitArgument}}
			for _, operation := range []string{"catalog", "connection"} {
				t.Run(operation, func(t *testing.T) {
					assertMetadataFailureGuidance(t, p, operation, []string{tc.guidance, tc.credential})
				})
			}
		})
	}
}

func assertMetadataFailureGuidance(t *testing.T, p model.Provider, operation string, hints []string) {
	t.Helper()
	err := observeMetadataFixtureExit(t, p, operation)
	var transport *TransportError
	if !errors.As(err, &transport) || ClassifyFailure(err) != FailureTransient {
		t.Fatalf("early exit lost transport failure semantics: %v", err)
	}
	for _, hint := range append([]string{p.ID}, hints...) {
		if !strings.Contains(err.Error(), hint) {
			t.Errorf("early exit lacks selected profile guidance %q: %v", hint, err)
		}
	}
}

func observeMetadataFixtureExit(t *testing.T, p model.Provider, operation string) error {
	t.Helper()
	// Native nono gives each child a writable tmp directory in its own scratch
	// root. Observe that marker from the host without granting workspace writes.
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Setenv("WHIRLWIND_PROCESS_REGISTRY", tmp)
	t.Setenv("WHIRLWIND_EXECUTION_LAUNCHER", "")
	cwd, registry := t.TempDir(), t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	result := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		result <- metadataProbeFailure(ctx, p, cwd, registry, operation)
	}()
	defer func() { cancel(); <-done }()
	registration := filepath.Join(tmp, "temporary", "ww-run-*.active")
	phase := "wait for fixture to receive initialize"
	deadline := time.NewTimer(time.Minute)
	defer deadline.Stop()
	ticks := time.NewTicker(10 * time.Millisecond)
	defer ticks.Stop()
	initialized := false
	for {
		select {
		case err := <-result:
			if !initialized {
				t.Fatalf("ACP fixture exited before initialization readiness: %v", err)
			}
			return err
		case <-deadline.C:
			t.Fatalf("ACP metadata %s: %s timed out", operation, phase)
		case <-ticks.C:
			if initialized {
				continue
			}
			roots, err := filepath.Glob(registration)
			if err != nil {
				t.Fatal(err)
			}
			if len(roots) != 1 {
				continue
			}
			root := strings.TrimSuffix(filepath.Base(roots[0]), ".active")
			matches, err := filepath.Glob(filepath.Join("/private/tmp", root, "whirlwind-nono-state-*", "tmp", metadataReadyMarker))
			if err != nil {
				t.Fatal(err)
			}
			if len(matches) != 1 {
				continue
			}
			initialized = true
			phase = "classify controlled fixture exit after initialize"
			deadline.Reset(10 * time.Second)
			if err := os.WriteFile(filepath.Join(filepath.Dir(matches[0]), metadataExitMarker), nil, 0600); err != nil {
				t.Fatalf("release ACP fixture after initialization readiness: %v", err)
			}
		}
	}
}

func metadataProbeFailure(ctx context.Context, p model.Provider, cwd, registry, operation string) error {
	if operation == "catalog" {
		_, err := ModelsWithSupervisorDir(ctx, p, cwd, registry)
		return err
	}
	_, err := CheckConnectionWithSupervisorDir(ctx, p, cwd, registry)
	return err
}

func TestACPMetadataGuidanceCannotChangeFailureClassification(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("native ACP metadata execution requires macOS")
	}
	installProtocolOpenShell(t)
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, alias := range []string{"unauthorized", "unsupported"} {
		t.Run(alias, func(t *testing.T) {
			p := model.Provider{ID: alias, Kind: "acp", ACPProfile: "codex", Command: []string{executable, "-test.run=^TestACPMetadataEarlyExitHelper$", "--", metadataExitArgument}}
			failure := observeMetadataFixtureExit(t, p, "catalog")
			if failure == nil || ClassifyFailure(failure) != FailureTransient {
				t.Fatalf("provider alias changed a transient early exit classification: %v", failure)
			}
			combined := errors.Join(failure, errors.New("tool permission denied by sandbox"))
			if ClassifyFailure(combined) != FailurePolicy {
				t.Fatalf("metadata guidance hid a joined policy failure: %v", combined)
			}
		})
	}
}

func TestACPMetadataEarlyExitHelper(t *testing.T) {
	if !slices.Contains(os.Args, metadataExitArgument) {
		return
	}
	var request Message
	if err := json.NewDecoder(os.Stdin).Decode(&request); err != nil || request.Method != "initialize" {
		os.Exit(2)
	}
	if err := os.WriteFile(filepath.Join(os.TempDir(), metadataReadyMarker), nil, 0600); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	// Keep the scratch directory alive until the parent observes readiness.
	deadline := time.Now().Add(time.Minute)
	for {
		_, err := os.Stat(filepath.Join(os.TempDir(), metadataExitMarker))
		if err == nil {
			break
		}
		if !os.IsNotExist(err) || time.Now().After(deadline) {
			_, _ = fmt.Fprintln(os.Stderr, "fixture did not receive exit request:", err)
			os.Exit(2)
		}
		time.Sleep(10 * time.Millisecond)
	}
	_, _ = fmt.Fprintln(os.Stderr, "fixture stopped before ACP initialization")
	os.Exit(1)
}
