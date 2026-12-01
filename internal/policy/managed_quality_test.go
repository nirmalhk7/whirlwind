package policy

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"whirlwind/internal/model"
)

func TestManagedNativeQualityRootPreflight(t *testing.T) {
	parent := t.TempDir()
	checkout := filepath.Join(parent, "checkout")
	if err := os.Mkdir(checkout, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(parent, "file")
	if err := os.WriteFile(file, []byte("existing file"), 0600); err != nil {
		t.Fatal(err)
	}
	external := filepath.Join(parent, "quality")
	for _, tc := range []struct {
		name, root string
		grant      bool
		wantError  bool
	}{
		{name: "missing root", wantError: true},
		{name: "grant without root", grant: true, wantError: true},
		{name: "root without grant", root: external},
		{name: "root with grant", root: external, grant: true},
		{name: "root occupied by file", root: file, wantError: true},
		{name: "root below file", root: filepath.Join(file, "quality"), wantError: true},
		{name: "root inside checkout", root: filepath.Join(checkout, "quality"), wantError: true},
		{name: "root contains checkout", root: parent, wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var rules model.Policy
			if tc.root != "" {
				rules.Quality = &model.QualityPolicy{Root: tc.root}
			}
			if tc.grant {
				rules.Sandbox = &model.SandboxPolicy{AllowedDomains: []string{"distribution.invalid"}}
			}
			err := CheckManagedNativeQualityRoot(rules, checkout)
			if tc.wantError {
				if err == nil || !strings.Contains(err.Error(), "set quality.root to an absolute, dedicated directory") {
					t.Fatalf("missing quality.root remediation: %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
		})
	}
	if _, err := os.Stat(external); !os.IsNotExist(err) {
		t.Fatalf("preflight created the quality root: %v", err)
	}
}
