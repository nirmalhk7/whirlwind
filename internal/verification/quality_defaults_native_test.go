package verification

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"whirlwind/internal/model"
)

const (
	defaultQualityFixtureCatalogCheck = "effective-catalog"
	nativeGitleaksPackage             = "8.29.1-cc562a26256f"
	nativeGitleaksDarwinARM64         = "6b4a0d6f46c72e3154f22223fcae893a72ae6ac951ea2d5736c5d7b001df9029"
)

func TestPreparedDefaultConfigurationRunsActualGitleaks(t *testing.T) {
	if _, err := exec.LookPath("qlty"); err != nil {
		t.Fatalf("installed Qlty required for default qualification: %v", err)
	}
	binary, base := parityRunnerFixture(t)
	manifest := projectSetupFixture(t, base, nil)
	root := t.TempDir()
	t.Cleanup(func() {
		_ = filepath.WalkDir(filepath.Join(root, "jobs"), func(path string, entry os.DirEntry, err error) error {
			if err == nil && entry.IsDir() {
				_ = os.Chmod(path, 0700)
			}
			return nil
		})
	})
	manifest.Root = filepath.Join(root, "jobs", manifest.JobID)
	manifest.Quality = &model.QualitySnapshot{Root: root, Files: map[string]string{".qlty/qlty.toml": "config_version = \"0\"\n[[source]]\nname = \"default\"\ndefault = true\n"}}
	manifest.Commands = []JobCommand{{Name: "catalog", Command: []string{"qlty", "config", "show", "--no-upgrade-check"}, TimeoutSeconds: 30}}
	report, err := RunLocalJob(context.Background(), binary, manifest, nil)
	if err != nil || !report.Passed {
		t.Fatalf("native catalog discovery failed: %+v %v", report, err)
	}
	catalog, _, err := ReadJobStreams(manifest.Root, 0)
	requireVerificationSuccess(t, err)
	snapshot, err := manifest.PrepareQualityDefaults([]byte(catalog))
	requireVerificationSuccess(t, err)
	manifest.JobID, manifest.OperationID = defaultQualityFixtureCatalogCheck, defaultQualityFixtureCatalogCheck
	manifest.Root = filepath.Join(root, "jobs", manifest.JobID)
	manifest.Quality = &snapshot
	manifest.Commands = []JobCommand{{Name: defaultQualityFixtureCatalogCheck, Command: []string{"qlty", "config", "show", "--no-upgrade-check"}, TimeoutSeconds: 30}}
	report, err = RunLocalJob(context.Background(), binary, manifest, nil)
	if err != nil || !report.Passed {
		t.Fatalf("effective catalog discovery failed: %+v %v", report, err)
	}
	effectiveCatalog, _, err := ReadJobStreams(manifest.Root, 0)
	requireVerificationSuccess(t, err)
	snapshot.PluginCatalog = []byte(effectiveCatalog)
	writeNativeDefaultProbe(t, &manifest)
	manifest.JobID, manifest.OperationID = "qualification", "qualification"
	manifest.Root = filepath.Join(root, "jobs", manifest.JobID)
	manifest.Quality = &snapshot
	argv := []string{"qlty", "check", "--upstream", "HEAD", "--fix", "--no-progress", "--sarif"}
	manifest.Commands = []JobCommand{{Name: "quality", Mode: "autofix", Command: argv, ReportFormat: "sarif", TimeoutSeconds: 60}}
	manifest.Commands = append(manifest.Commands, JobCommand{Name: "quality-confirmation", Mode: "verify", Command: []string{"qlty", "check", "--all", "--no-fix", "--no-progress", "--sarif"}, ReportFormat: "sarif", TimeoutSeconds: 60})
	tools := provisionNativeQltyTools(t, manifest, "")
	scanner := filepath.Join(tools, "gitleaks", nativeGitleaksPackage, "gitleaks")
	requireVerificationSuccess(t, os.Chmod(scanner, 0755))
	restricted := filepath.Join(t.TempDir(), "verification-with-private-umask")
	requireVerificationSuccess(t, os.WriteFile(restricted, []byte("#!/bin/sh\numask 077\nexec "+strconv.Quote(binary)+"\n"), 0700))
	binary = restricted
	manifest.SetupQltyTools, err = FreezeSetupQltyTools(tools)
	requireVerificationSuccess(t, err)
	report, err = RunLocalJob(context.Background(), binary, manifest, nil)
	if err != nil || report.Passed || len(report.Results) != 2 || report.Results[0].Status != "fail" || report.Results[1].Status != "fail" {
		failNativeQltyJob(t, manifest, "default scanners did not report intentional canaries", report, err)
	}
	output, _, err := ReadJobStreams(manifest.Root, 0)
	requireVerificationSuccess(t, err)
	assertNativeDefaultCanary(t, output)
	qualifiedSnapshot := snapshot
	qualifiedSnapshot.Identity = report.QualityIdentity
	manifest.JobID, manifest.OperationID = "candidate", "candidate"
	manifest.Root = filepath.Join(root, "jobs", manifest.JobID)
	manifest.Quality = &qualifiedSnapshot
	manifest.SetupQltyTools = nil
	manifest.Commands = manifest.Commands[:1]
	manifest.Commands[0].Mode = "verify"
	manifest.Commands[0].Command = []string{"qlty", "check", "--all", "--no-fix", "--no-progress", "--sarif"}
	candidateReport, candidateErr := RunLocalJob(context.Background(), binary, manifest, nil)
	if candidateErr != nil || candidateReport.Passed || len(candidateReport.Results) != 1 || candidateReport.Results[0].Status != "fail" ||
		!model.SameQualityIdentity(report.QualityIdentity, candidateReport.QualityIdentity) {
		failNativeQltyJob(t, manifest, "candidate did not reuse qualified runtime identity", candidateReport, candidateErr)
	}
	candidateOutput, _, err := ReadJobStreams(manifest.Root, 0)
	requireVerificationSuccess(t, err)
	assertNativeDefaultCanary(t, candidateOutput)
	if _, err := os.Lstat(filepath.Join(manifest.Repository, ".qlty")); !os.IsNotExist(err) {
		t.Fatalf("default scanner preparation polluted original source: %v", err)
	}
	if output := nativeDefaultGit(t, manifest.Repository, "status", "--porcelain"); output != "" {
		t.Fatalf("default scanners changed original source: %s", output)
	}
}

// Only fixed test configurations reach the host installer, in a fresh repo
// without inherited credentials. The verifier subsequently runs the actual
// scan offline and freezes its observed plugin catalog and runtime identity.
func seedNativeQltyTools(t *testing.T, manifest JobManifest, localTool string) {
	t.Helper()
	tools := provisionNativeQltyTools(t, manifest, localTool)
	digest, err := hashQualityTree(tools)
	requireVerificationSuccess(t, err)
	target := filepath.Join(manifest.Root, "runtime", manifest.Commands[0].Name, "home", ".qlty", "cache", "tools")
	requireVerificationSuccess(t, copyApprovedQualityTree(t.Context(), tools, target, digest))
}

func provisionNativeQltyTools(t *testing.T, manifest JobManifest, localTool string) string {
	t.Helper()
	home, repo := t.TempDir(), t.TempDir()
	tools := filepath.Join(home, ".qlty", "cache", "tools")
	nativeDefaultGit(t, repo, "init", "--quiet", "--template=")
	for name, contents := range manifest.Quality.Files {
		path := filepath.Join(repo, name)
		requireVerificationSuccess(t, os.MkdirAll(filepath.Dir(path), 0700))
		requireVerificationSuccess(t, os.WriteFile(path, []byte(contents), 0600))
	}
	install := func(plugin string) {
		t.Helper()
		command := exec.CommandContext(t.Context(), "qlty", "install", "--no-progress", "--filter", plugin)
		command.Dir = repo
		command.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "CI=true"}
		if out, err := command.CombinedOutput(); err != nil {
			t.Fatalf("host Qlty provisioning for %s failed: %v %s", plugin, err, out)
		}
	}
	if provisioned := os.Getenv("WHIRLWIND_TEST_QLTY_TOOLS"); provisioned != "" {
		tool := filepath.Join(tools, "gitleaks")
		requireVerificationSuccess(t, os.MkdirAll(tool, 0700))
		source := filepath.Join(provisioned, "gitleaks")
		requireVerificationSuccess(t, os.CopyFS(filepath.Join(tool, nativeGitleaksPackage), os.DirFS(filepath.Join(source, nativeGitleaksPackage))))
		for _, suffix := range []string{".done", ".lock"} {
			marker := nativeGitleaksPackage + suffix
			data, err := os.ReadFile(filepath.Join(source, marker))
			requireVerificationSuccess(t, err)
			if len(data) != 0 {
				t.Fatalf("expected empty Qlty marker %s", marker)
			}
			requireVerificationSuccess(t, os.WriteFile(filepath.Join(tool, marker), data, 0600))
		}
	} else {
		install("gitleaks")
	}
	if localTool != "" {
		install(localTool)
	}
	hash, _, err := hashRegularFile(filepath.Join(tools, "gitleaks", nativeGitleaksPackage, "gitleaks"), 64<<20)
	requireVerificationSuccess(t, err)
	if hash != nativeGitleaksDarwinARM64 {
		t.Fatalf("Gitleaks does not match the official macOS ARM64 release: %s", hash)
	}
	return tools
}

func failNativeQltyJob(t *testing.T, manifest JobManifest, reason string, report JobReport, err error) {
	t.Helper()
	_, diagnostics, streamErr := ReadJobStreams(manifest.Root, 0)
	t.Fatalf("%s: %+v %v; scanner diagnostics: %s (read error: %v)", reason, report, err, diagnostics[:min(2048, len(diagnostics))], streamErr)
}

func writeNativeDefaultProbe(t *testing.T, manifest *JobManifest) {
	t.Helper()
	content := "token = \"" + "gh" + "p_" + strings.Repeat("aB3cD4eF5gH6", 3) + "\"\n"
	if err := os.WriteFile(filepath.Join(manifest.Repository, "probe.txt"), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	nativeDefaultGit(t, manifest.Repository, "add", ".")
	nativeDefaultGit(t, manifest.Repository, "-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null", "commit", "-m", "Harmless native scanner qualification canaries")
	manifest.CandidateCommit = nativeDefaultGit(t, manifest.Repository, "rev-parse", "HEAD")
	manifest.CandidateTree = nativeDefaultGit(t, manifest.Repository, "rev-parse", "HEAD^{tree}")
}

func nativeDefaultGit(t *testing.T, root string, args ...string) string {
	t.Helper()
	command := exec.Command("git", append([]string{"-C", root}, args...)...)
	command.Env = append(os.Environ(), "GIT_AUTHOR_NAME=Qualification", "GIT_AUTHOR_EMAIL=qualification@localhost", "GIT_COMMITTER_NAME=Qualification", "GIT_COMMITTER_EMAIL=qualification@localhost")
	raw, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("native qualification Git: %v %s", err, raw)
	}
	return strings.TrimSpace(string(raw))
}

func assertNativeDefaultCanary(t *testing.T, raw string) {
	t.Helper()
	var document struct {
		Runs []struct {
			Results []struct {
				RuleID    string `json:"ruleId"`
				Locations []struct {
					Physical struct {
						Artifact struct {
							URI string `json:"uri"`
						} `json:"artifactLocation"`
					} `json:"physicalLocation"`
				} `json:"locations"`
			} `json:"results"`
		} `json:"runs"`
	}
	if err := json.Unmarshal([]byte(raw), &document); err != nil {
		t.Fatal(err)
	}
	for _, run := range document.Runs {
		for _, result := range run.Results {
			for _, location := range result.Locations {
				if strings.HasPrefix(result.RuleID, "gitleaks:") && location.Physical.Artifact.URI == "probe.txt" {
					return
				}
			}
		}
	}
	t.Fatalf("default Gitleaks rules did not detect the canary: %s", raw)
}
