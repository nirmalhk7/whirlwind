package verification

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNativeVerificationSharesGeneratedFilesInsideDisposableCheckout(t *testing.T) {
	binary, manifest := parityRunnerFixture(t)
	sourceFile := filepath.Join(manifest.Repository, "generated.txt")
	manifest.Commands = []JobCommand{
		{Name: "prepare", Command: []string{"/bin/sh", "-c", `printf ready > generated.txt || exit 1
if (printf outside > "$1") 2>/dev/null; then exit 2; fi
if (printf broken > .git/HEAD) 2>/dev/null; then exit 3; fi`, "fixture", sourceFile}, TimeoutSeconds: 30},
		{Name: "verify", Command: []string{"/bin/sh", "-c", `test "$(cat generated.txt)" = ready`}, DependsOn: []string{"prepare"}, TimeoutSeconds: 30},
	}
	report, err := RunLocalJob(t.Context(), binary, manifest, nil)
	requireVerificationSuccess(t, err)
	if !report.Passed {
		t.Fatalf("generated file was unavailable to the dependent check: %+v", report.Results)
	}
	if _, err := os.Lstat(sourceFile); !os.IsNotExist(err) {
		t.Fatalf("verification wrote to the original checkout: %v", err)
	}
}

func TestNativeVerificationRejectsTrackedChangesFromOptionalCommand(t *testing.T) {
	binary, manifest := parityRunnerFixture(t)
	file := filepath.Join(manifest.Repository, "source.txt")
	requireVerificationSuccess(t, os.WriteFile(file, []byte("original"), 0600))
	nativeDefaultGit(t, manifest.Repository, "add", "source.txt")
	nativeDefaultGit(t, manifest.Repository, "-c", "commit.gpgsign=false", "commit", "-m", "Track fixture source")
	manifest.CandidateCommit = nativeDefaultGit(t, manifest.Repository, "rev-parse", "HEAD")
	manifest.CandidateTree = nativeDefaultGit(t, manifest.Repository, "rev-parse", "HEAD^{tree}")
	optional := false
	manifest.Commands = []JobCommand{
		{Name: "rewrite", Command: []string{"/bin/sh", "-c", "printf modified > source.txt"}, Required: &optional, TimeoutSeconds: 30},
		{Name: "verify", Command: []string{"/usr/bin/printf", "unexpected execution"}, TimeoutSeconds: 30},
	}
	report, err := RunLocalJob(t.Context(), binary, manifest, nil)
	requireVerificationSuccess(t, err)
	if report.Passed || report.Results[0].Error != "verification command changed frozen source" || report.Results[1].Output != "" {
		t.Fatalf("verification continued after changing pinned source: %+v", report.Results)
	}
	body, err := os.ReadFile(file)
	requireVerificationSuccess(t, err)
	if string(body) != "original" {
		t.Fatalf("source checkout changed: %q", body)
	}
}
