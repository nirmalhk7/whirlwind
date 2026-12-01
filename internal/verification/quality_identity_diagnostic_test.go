package verification

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"whirlwind/internal/execution"
	"whirlwind/internal/model"
)

func TestCaptureQualityIdentityNamesMissingCandidateEvidence(t *testing.T) {
	snapshot := &model.QualitySnapshot{}
	for _, tc := range []struct {
		name, output, runtime string
		snapshot              *model.QualitySnapshot
		want                  string
	}{
		{name: "configuration", runtime: "/unused", want: "frozen quality configuration is missing"},
		{name: "runtime", snapshot: snapshot, want: "isolated Qlty runtime directory is missing"},
		{name: "stdout", runtime: "/unused", snapshot: snapshot, want: "Inspect its saved stderr before starting a new run"},
		{name: "oversized", output: strings.Repeat("x", (1<<20)+1), runtime: "/unused", snapshot: snapshot, want: "exceeds the runtime identity evidence limit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			identity, err := captureQualityIdentity(tc.output, tc.runtime, "qlty", tc.snapshot, "")
			if identity != nil || err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("identity = %+v, error = %v; want no identity and %q", identity, err, tc.want)
			}
		})
	}
}

func TestCandidateUsesStoredQltyRuntimeIdentity(t *testing.T) {
	const output = `{"version":"2.1.0","runs":[{"tool":{"driver":{"name":"qlty","semanticVersion":"1.0.0","version":"1.0.0 fixture"}},"invocations":[{"executionSuccessful":true}],"results":[]}]}`
	command := JobCommand{Name: "quality", Command: []string{"qlty", "check", "--sarif"}, ReportFormat: "sarif", TimeoutSeconds: 5}
	candidate := stagingJobFixture(t, command)
	qualityRoot, err := filepath.EvalSymlinks(filepath.Dir(candidate.Root))
	requireVerificationSuccess(t, err)
	t.Cleanup(func() {
		_ = filepath.WalkDir(qualityRoot, func(path string, entry os.DirEntry, err error) error {
			if err == nil && entry.IsDir() {
				return os.Chmod(path, 0700)
			}
			return err
		})
	})
	setup := candidate
	setup.JobID, setup.Purpose, setup.ProjectID, setup.OperationID = "qualified", ProjectSetupPurpose, "project", "qualified"
	setup.PlanID, setup.PlanVersion, setup.PlanHash = "", 0, ""
	setup.Root = filepath.Join(qualityRoot, "jobs", setup.JobID)
	setup.Quality = &model.QualitySnapshot{
		Root: qualityRoot, Files: map[string]string{qualityFixtureQltyPath: "config_version = \"0\"\n"},
		PluginCatalog: []byte("plugins:\n  gitleaks:\n    version: 1.2.3\n"),
	}
	runtimeDir := filepath.Join(setup.Root, "runtime", command.Name)
	tool := filepath.Join(runtimeDir, "home", ".qlty", "cache", "tools", "gitleaks")
	pkg := filepath.Join(tool, qualityFixtureScannerPackage)
	requireVerificationSuccess(t, os.MkdirAll(pkg, 0700))
	requireVerificationSuccess(t, os.WriteFile(filepath.Join(pkg, "asset"), []byte("inert runtime"), 0500))
	requireVerificationSuccess(t, os.WriteFile(filepath.Join(tool, qualityFixtureScannerMarker), nil, 0600))
	requireVerificationSuccess(t, os.WriteFile(filepath.Join(tool, qualityFixtureScannerPackage+".lock"), nil, 0600))
	executable := filepath.Join(runtimeDir, "qlty")
	requireVerificationSuccess(t, os.WriteFile(executable, []byte("inert executable identity"), 0500))
	binaryHash, err := hashQltyExecutable(executable)
	requireVerificationSuccess(t, err)
	catalogHash, err := HashQltyPluginCatalog(setup.Quality.PluginCatalog)
	requireVerificationSuccess(t, err)
	evidence := jobQltyEvidence{executable: executable, binaryHash: binaryHash, catalogHash: catalogHash}
	recordQltyFixtureResult(t, setup, output, evidence, "", false)
	requireVerificationSuccess(t, runJournaledQltyFixture(t, setup))
	qualified, err := readJobReport(setup)
	requireVerificationSuccess(t, err)

	snapshot := *setup.Quality
	snapshot.Identity = qualified.QualityIdentity
	snapshot.PluginCatalog = nil // Candidate approvals retain the qualified identity.
	candidate.Quality = &snapshot
	for _, tc := range []struct {
		name, output, commandError, want string
		changeRuntime                    bool
	}{
		{name: "missing-sarif", commandError: "exit status 3", want: "Inspect its saved stderr before starting a new run (command: exit status 3)"},
		{name: "changed-version", output: strings.Replace(output, "1.0.0 fixture", "1.0.1 fixture", 1), want: "reported Qlty version differs). Rerun project setup and approval"},
		{name: "changed-runtime", output: output, changeRuntime: true, want: "scanner runtime tree digest differs). Rerun project setup and approval"},
		{name: "retry-matches", output: output},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := candidate
			m.JobID = tc.name
			m.Root = filepath.Join(qualityRoot, "jobs", m.JobID)
			recordQltyFixtureResult(t, m, tc.output, evidence, tc.commandError, tc.changeRuntime)
			err := runJournaledQltyFixture(t, m)
			if tc.want != "" {
				if err == nil || !strings.HasPrefix(err.Error(), `Qlty check "quality":`) || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("candidate error = %v, want %q", err, tc.want)
				}
				if _, readErr := readJobReport(m); !os.IsNotExist(readErr) {
					t.Fatalf("rejected candidate published a completed report: %v", readErr)
				}
				return
			}
			requireVerificationSuccess(t, err)
			saved, err := readJobReport(m)
			requireVerificationSuccess(t, err)
			if !saved.Passed || !model.SameQualityIdentity(qualified.QualityIdentity, saved.QualityIdentity) {
				t.Fatalf("stored candidate identity differs from qualification: %+v", saved)
			}
		})
	}
}

func recordQltyFixtureResult(t *testing.T, m JobManifest, output string, evidence jobQltyEvidence, commandError string, changeRuntime bool) {
	t.Helper()
	r := stagingJobOpen(t, m)
	defer r.close()
	runtimeDir := filepath.Join(m.Root, "runtime", m.Commands[0].Name)
	if m.Quality.Identity != nil {
		profile := execution.Profile{RuntimeDir: runtimeDir}
		requireVerificationSuccess(t, r.prepareQltyRuntime(t.Context(), m.Repository, &profile))
	}
	if changeRuntime {
		lock := filepath.Join(runtimeDir, "home", ".qlty", "cache", "tools", "gitleaks", qualityFixtureScannerPackage+".lock")
		requireVerificationSuccess(t, os.WriteFile(lock, []byte("changed lock fixture"), 0600))
	}
	result := stagingResult(t, r, 0, true)
	if commandError != "" {
		exit := 3
		result.Status, result.Passed, result.ExitCode, result.Error = "fail", false, &exit, commandError
	}
	r.acceptQltyIdentity(&result, []byte(output), runtimeDir, evidence)
	journalStagingResult(t, r, 0, result)
}

func runJournaledQltyFixture(t *testing.T, m JobManifest) error {
	t.Helper()
	_, err := runStagingJob(t, m, func(JobEvent) error {
		t.Fatal("journaled Qlty check was replayed")
		return nil
	})
	return err
}

func TestAcceptQltyIdentityPreservesCommandErrorAndSavedStderr(t *testing.T) {
	runner := jobRunner{manifest: JobManifest{Quality: &model.QualitySnapshot{}}}
	var result JobResult
	result.Status, result.Error, result.Diagnostics = "fail", "exit status 3", "scanner stderr"
	runner.acceptQltyIdentity(&result, nil, t.TempDir(), jobQltyEvidence{})
	if result.Status != "error" || result.Passed || result.QualityIdentity != nil {
		t.Fatalf("missing identity did not fail closed: %+v", result)
	}
	if !strings.Contains(result.Error, "Qlty command produced no SARIF on stdout") ||
		!strings.Contains(result.Error, "exit status 3") {
		t.Fatalf("missing identity did not preserve the command error: %q", result.Error)
	}
	if result.Diagnostics != "scanner stderr" {
		t.Fatalf("missing identity did not preserve stderr: %q", result.Diagnostics)
	}
}
