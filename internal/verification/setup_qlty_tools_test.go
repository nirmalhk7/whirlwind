package verification

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDefaultSetupStagesOnlyInstalledGitleaks(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	tools := filepath.Join(home, ".qlty", "cache", "tools")
	scanner := filepath.Join(tools, "gitleaks", "8.29.1-cc562a26256f", "gitleaks")
	requireVerificationSuccess(t, os.MkdirAll(filepath.Dir(scanner), 0700))
	requireVerificationSuccess(t, os.WriteFile(scanner, []byte("installed scanner"), 0700))
	requireVerificationSuccess(t, os.WriteFile(filepath.Join(tools, "unrelated"), []byte("omit"), 0600))
	target := filepath.Join(t.TempDir(), "tools")
	t.Cleanup(func() {
		_ = filepath.WalkDir(target, func(path string, entry os.DirEntry, err error) error {
			if err == nil && entry.IsDir() {
				return os.Chmod(path, 0700)
			}
			return err
		})
	})

	seed, err := FreezeDefaultQltyTools()
	requireVerificationSuccess(t, err)
	if seed == nil {
		t.Fatal("expected a frozen installed scanner")
	}
	requireVerificationSuccess(t, seed.stage(t.Context(), target))
	body, err := os.ReadFile(filepath.Join(target, "gitleaks", "8.29.1-cc562a26256f", "gitleaks"))
	requireVerificationSuccess(t, err)
	if string(body) != "installed scanner" {
		t.Fatalf("unexpected staged scanner: %q", body)
	}
	if _, err := os.Stat(filepath.Join(target, "unrelated")); !os.IsNotExist(err) {
		t.Fatalf("staged unrelated cache content: %v", err)
	}
	requireVerificationSuccess(t, os.WriteFile(scanner, []byte("replaced after freeze"), 0700))
	if err := seed.stage(t.Context(), filepath.Join(t.TempDir(), "tools")); err == nil {
		t.Fatal("accepted a changed scanner")
	}
}
