package verification

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"whirlwind/internal/execution"
)

const (
	offlineFixtureCanaryText  = "synthetic only"
	offlineFixtureGitRevParse = "rev-parse"
)

const offlineFixtureImage = "golang@sha256:87c65a688975c0b1d4585d204874c45ca78354670e3a5f11368c5a492303d696"

func TestOfflineDockerManifestRequiresExplicitNarrowAuthority(t *testing.T) {
	m := JobManifest{Version: 1, JobID: "test", PlanID: "plan", PlanVersion: 1, PlanHash: "plan-hash",
		ConfigurationHash: "configuration", Root: "/verification", Repository: "/repository",
		CandidateCommit: strings.Repeat("1", 40), CandidateTree: strings.Repeat("2", 40), BaseCommit: strings.Repeat("3", 40),
		OfflineDockerImage: offlineFixtureImage, Commands: []JobCommand{{Name: "test", Command: []string{"go", "test"}, TimeoutSeconds: 30}}}
	requireVerificationSuccess(t, m.validateDefinition())
	for name, change := range map[string]func(*JobManifest){
		"floating tag":     func(m *JobManifest) { m.OfflineDockerImage = "golang:latest" },
		"native launcher":  func(m *JobManifest) { m.Launcher = "/native" },
		"autofix":          func(m *JobManifest) { m.Commands[0].Mode = "autofix" },
		"host environment": func(m *JobManifest) { m.Commands[0].Environment = map[string]string{"PATH": "/some/path"} },
		"writable output":  func(m *JobManifest) { m.Commands[0].OutputPaths = []string{"reports"} },
		"optional command": func(m *JobManifest) { required := false; m.Commands[0].Required = &required },
		"scanner":          func(m *JobManifest) { m.Commands[0].Command = []string{"qlty", "check"} },
	} {
		t.Run(name, func(t *testing.T) {
			bad := m
			bad.Commands = append([]JobCommand(nil), m.Commands...)
			change(&bad)
			if err := bad.validateDefinition(); err == nil {
				t.Fatal("unsupported manifest was accepted")
			}
		})
	}
	if runtime.GOOS == "linux" {
		m.OfflineDockerImage, m.Launcher = "", "/native"
		if err := m.Validate(); err == nil {
			t.Fatal("native Linux verifier was accidentally enabled")
		}
	}
}

func TestOfflineDockerManagedManifestPinsPolicyAndImage(t *testing.T) {
	policyHash := strings.Repeat("a", 64)
	base := strings.Repeat("1", 40)
	m := JobManifest{Version: 1, JobID: "job", PlanID: "plan", PlanVersion: 1, PlanHash: "document",
		ConfigurationHash: "selected-configuration", Root: "/evidence", Repository: "/repository", ProjectID: "project",
		CandidateCommit: strings.Repeat("2", 40), CandidateTree: strings.Repeat("3", 40), BaseCommit: base,
		OfflineDockerImage: offlineFixtureImage, PolicyHash: policyHash, Commands: []JobCommand{{Name: "test", Command: []string{"go", "test"}, TimeoutSeconds: 30}}}
	if m.validateDefinition() == nil {
		t.Fatal("managed checks accepted an unqualified image")
	}
	m.OfflineImageID = "sha256:" + strings.Repeat("b", 64)
	requireVerificationSuccess(t, m.validateDefinition())
	changes := m
	changes.PolicyHash = strings.Repeat("c", 64)
	if m.Digest() == changes.Digest() {
		t.Fatal("policy change did not invalidate the execution identity")
	}
	m.Purpose, m.OperationID = ProjectSetupPurpose, m.JobID
	m.PlanID, m.PlanVersion, m.PlanHash, m.OfflineImageID = "", 0, "", ""
	m.ConfigurationHash, m.CandidateCommit = policyHash, base
	requireVerificationSuccess(t, m.validateDefinition())
	m.ConfigurationHash = "different policy"
	if m.validateDefinition() == nil {
		t.Fatal("offline setup accepted different policy and configuration identities")
	}
}

func TestOfflineDockerShippedVerifier(t *testing.T) {
	image := os.Getenv("WHIRLWIND_TEST_OFFLINE_DOCKER_IMAGE")
	if image == "" {
		if os.Getenv("WHIRLWIND_TEST_OFFLINE_DOCKER_REQUIRED") == "1" {
			t.Fatal("required Linux rootless Docker acceptance image was not configured")
		}
		t.Skip("set a locally available immutable Linux Go Alpine image to test managed rootless Docker")
	}
	if runtime.GOOS != "linux" {
		t.Fatal("the physical offline verifier test requires Linux")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	root := t.TempDir()
	repo := filepath.Join(root, "repository")
	requireVerificationSuccess(t, os.Mkdir(repo, 0700))
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(ctx, "git", append([]string{"-C", repo}, args...)...)
		raw, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("fixture git %v: %v: %s", args, err, raw)
		}
		return strings.TrimSpace(string(raw))
	}
	write := func(path, body string) {
		t.Helper()
		requireVerificationSuccess(t, os.WriteFile(filepath.Join(repo, path), []byte(body), 0600))
	}
	commit := func() (string, string) {
		git("add", "--all")
		git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "-qm", "fixture")
		return git(offlineFixtureGitRevParse, "HEAD"), git(offlineFixtureGitRevParse, "HEAD^{tree}")
	}
	git("init", "-q", "-b", "offline-fixture")
	write(".gitattributes", "go.mod filter=canary export-ignore\n")
	write("go.mod", "module example.test/offline\ngo 1.23.0\n")
	write("result.go", "package result\nfunc Result() bool { return true }\n")
	write("result_test.go", "package result\nimport \"testing\"\nfunc TestResult(t *testing.T) { if !Result() { t.Fatal(\"Result must return true\") } }\n")
	base, baseTree := commit()
	write("result.go", "package result\nfunc Result() bool { return false }\n")
	red, redTree := commit()
	write("result.go", "package result\nfunc Result() bool { return true }\n")
	green, greenTree := commit()
	write("untracked-canary", "do not export")
	filterCanary := filepath.Join(root, "filter-was-run")
	git("config", "filter.canary.smudge", "cat; touch '"+filterCanary+"'")
	before := git("status", "--porcelain")
	canaryPath := filepath.Join(root, "outside-canary")
	requireVerificationSuccess(t, os.WriteFile(canaryPath, []byte(offlineFixtureCanaryText), 0600))
	t.Setenv("WHIRLWIND_TEST_OFFLINE_HOST_CANARY", offlineFixtureCanaryText)

	verifier := filepath.Join(root, "whirlwind-verify")
	build := exec.CommandContext(ctx, "go", "build", "-buildvcs=false", "-o", verifier, "../../cmd/whirlwind-verify")
	if raw, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build shipped verifier: %v: %s", err, raw)
	}
	manifest := func(id, candidate, tree string) JobManifest {
		return JobManifest{Version: 1, JobID: id, PlanID: "approved-plan", PlanVersion: 2, PlanHash: "approved-document",
			ConfigurationHash: "approved-config", CandidateCommit: candidate, CandidateTree: tree, BaseCommit: base,
			Repository: repo, Root: filepath.Join(root, id), OfflineDockerImage: image, Commands: []JobCommand{
				{Name: "test", Command: []string{"go", "test", "-mod=readonly", "-count=1", "-json", "./..."}, TimeoutSeconds: 80, ReportFormat: "go-test-json"},
				{Name: "isolation", Command: []string{"sh", "-eu", "-c", offlineIsolationControl, "control", canaryPath}, TimeoutSeconds: 12},
			}}
	}
	policyHash := strings.Repeat("a", 64)
	setupManifest := manifest("managed-setup", base, baseTree)
	setupManifest.Purpose, setupManifest.ProjectID, setupManifest.OperationID = ProjectSetupPurpose, "project_offline_fixture", "managed-setup"
	setupManifest.PlanID, setupManifest.PlanHash, setupManifest.PlanVersion = "", "", 0
	setupManifest.PolicyHash, setupManifest.ConfigurationHash = policyHash, policyHash
	setupReport, err := RunLocalJob(ctx, verifier, setupManifest, nil)
	requireVerificationSuccess(t, err)
	if !setupReport.Passed || setupReport.Purpose != ProjectSetupPurpose || setupReport.ProjectID != setupManifest.ProjectID || len(setupReport.Results) != len(setupManifest.Commands) {
		t.Fatalf("managed setup did not produce complete passing evidence: %+v", setupReport)
	}
	qualifiedImage := setupReport.Results[0].Runtime.ImageID
	if !execution.IsOfflineDockerImageID(qualifiedImage) {
		t.Fatalf("managed setup omitted the immutable image identity: %q", qualifiedImage)
	}
	for _, result := range setupReport.Results {
		if result.Status != "pass" || result.Runtime.ImageID != qualifiedImage || !result.Runtime.CleanupVerified {
			t.Fatalf("managed setup check lacks image and cleanup proof: %+v", result)
		}
	}
	_, baseResult := assertOfflineDockerJob(t, ctx, verifier, manifest("baseline", base, baseTree), "pass")
	redReport, redResult := assertOfflineDockerJob(t, ctx, verifier, manifest("regression-red", red, redTree), "fail")
	if redReport.Passed || !IsStructuredTestFailure(redResult) {
		t.Fatal("failed assertion was not detected from the actual verifier output")
	}
	greenManifest := manifest("regression-green", green, greenTree)
	greenReport, greenResult := assertOfflineDockerJob(t, ctx, verifier, greenManifest, "pass")
	requireVerificationSuccess(t, RegressionEvidenceError(baseResult, redResult, greenResult))
	stale := greenManifest
	stale.CandidateCommit = red
	if greenReport.Validate(stale) == nil {
		t.Fatal("report accepted a changed candidate")
	}
	assertOfflineJobReplay(t, ctx, verifier, greenManifest, greenReport)
	managedFailure := manifest("managed-regression", red, redTree)
	managedFailure.ProjectID, managedFailure.PolicyHash, managedFailure.OfflineImageID = setupManifest.ProjectID, policyHash, qualifiedImage
	managedReport, err := RunLocalJob(ctx, verifier, managedFailure, nil)
	requireVerificationSuccess(t, err)
	if managedReport.Passed || managedReport.Results[0].Status != "fail" || !managedReport.Results[0].Runtime.CleanupVerified || managedReport.Results[0].Runtime.ImageID != qualifiedImage {
		t.Fatalf("managed candidate failure did not retain qualified execution evidence: %+v", managedReport.Results[0])
	}
	managedOutput, _, err := ReadJobStreams(managedFailure.Root, 0)
	requireVerificationSuccess(t, err)
	if !strings.Contains(managedOutput, "Result must return true") {
		t.Fatalf("managed candidate failure output was not retained: %q", managedOutput)
	}
	if _, err := os.Stat(filepath.Join(managedFailure.Root, "report.json")); err != nil {
		t.Fatalf("managed candidate failure report was not retained: %v", err)
	}
	missing := manifest("missing-image", green, greenTree)
	missing.OfflineDockerImage = "golang@sha256:" + strings.Repeat("0", 64)
	if _, err := RunLocalJob(ctx, verifier, missing, nil); err == nil || !strings.Contains(err.Error(), "already be present locally") {
		t.Fatalf("missing image did not fail closed: %v", err)
	}
	assertOfflineJobDeadline(t, ctx, verifier, manifest("expired", green, greenTree))
	if git("status", "--porcelain") != before || git(offlineFixtureGitRevParse, "HEAD") != green {
		t.Fatal("offline verifier changed the input checkout")
	}
	canary, err := os.ReadFile(canaryPath)
	requireVerificationSuccess(t, err)
	if _, err := os.Stat(filterCanary); !os.IsNotExist(err) {
		t.Fatalf("host Git smudge filter executed: %v", err)
	}
	if string(canary) != offlineFixtureCanaryText {
		t.Fatal("outside canary changed")
	}
}

func assertOfflineDockerJob(t *testing.T, ctx context.Context, verifier string, m JobManifest, expectedStatus string) (JobReport, Result) {
	t.Helper()
	report, err := RunLocalJob(ctx, verifier, m, nil)
	requireVerificationSuccess(t, err)
	check := report.Results[0]
	if check.Status != expectedStatus || !check.Runtime.CleanupVerified || check.Runtime.Kind != "docker-offline" ||
		report.CandidateCommit != m.CandidateCommit || report.CandidateTree != m.CandidateTree {
		t.Fatalf("incorrect command or candidate evidence: %+v", check)
	}
	if report.Results[1].Status != "pass" || !strings.Contains(report.Results[1].Output, "offline controls passed") {
		t.Fatalf("physical isolation controls failed: %+v", report.Results[1])
	}
	value := check.Result
	value.Output, _, err = ReadJobStreams(m.Root, 0)
	requireVerificationSuccess(t, err)
	t.Logf("%s commit=%s tree=%s status=%s container=%s cleaned=%t", m.JobID, m.CandidateCommit, m.CandidateTree, check.Status, check.Runtime.SandboxID, check.Runtime.CleanupVerified)
	return report, value
}

func assertOfflineJobReplay(t *testing.T, ctx context.Context, verifier string, greenManifest JobManifest, greenReport JobReport) {
	t.Helper()
	// The same job can reopen its journal, preserving container identity and raw evidence.
	reopened, err := RunLocalJob(ctx, verifier, greenManifest, nil)
	requireVerificationSuccess(t, err)
	if reopened.Results[0].Runtime.SandboxID != greenReport.Results[0].Runtime.SandboxID {
		t.Fatal("completed check ran again on restart")
	}
	requireVerificationSuccess(t, os.WriteFile(filepath.Join(greenManifest.Root, "streams", "000.stdout"), []byte("tampered output"), 0600))
	if greenReport.Validate(greenManifest) == nil {
		t.Fatal("report accepted tampered command output")
	}
	if _, err := RunLocalJob(ctx, verifier, greenManifest, nil); err == nil {
		t.Fatal("shipped verifier replayed or accepted a tampered report")
	}
}

func assertOfflineJobDeadline(t *testing.T, ctx context.Context, verifier string, expired JobManifest) {
	t.Helper()
	expired.Commands = []JobCommand{{Name: "deadline", Command: []string{"sh", "-c", "printf started; sleep 30"}, TimeoutSeconds: 5}}
	lapsed, err := RunLocalJob(ctx, verifier, expired, nil)
	requireVerificationSuccess(t, err)
	if lapsed.Passed || lapsed.Results[0].Status != "timeout" || !lapsed.Results[0].Runtime.CleanupVerified || lapsed.Results[0].Output != "started" || lapsed.Results[0].Runtime.SandboxID == "" {
		t.Fatalf("expired container remained eligible or was not reaped: %+v", lapsed.Results[0])
	}
	identity := lapsed.Results[0].Runtime.ExecutionID
	look := exec.CommandContext(ctx, "docker", "--host=unix:///var/run/docker.sock", "container", "ls", "--all", "--quiet", "--filter", "name=^/"+identity+"$")
	look.Env = []string{"HOME=" + filepath.Dir(expired.Root), "PATH=" + os.Getenv("PATH")}
	if remaining, err := look.CombinedOutput(); err != nil || strings.TrimSpace(string(remaining)) != "" {
		t.Fatalf("daemon still reports the timed-out container: %s (%v)", remaining, err)
	}
}

func TestOfflineDockerExportRejectsOmittedAndTranslatedContent(t *testing.T) {
	const blobID = "ce013625030ba8dba906f756967f9e9ca394464a" // Git blob of hello plus newline.
	full := blobID + " blob 6\nhello\n\n"
	for name, test := range map[string]struct {
		data   string
		accept bool
	}{"complete": {full, true}, "omitted": {}, "trailing": {full + "extra", false}, "changed": {strings.Replace(full, "hello", "HELLO", 1), false}} {
		t.Run(name, func(t *testing.T) {
			files, err := offlineTreeBlobs("100644 blob " + blobID + "\thello.txt\x00")
			requireVerificationSuccess(t, err)
			stage := t.TempDir()
			requireVerificationSuccess(t, os.Chmod(stage, 0700))
			if err := unpackOfflineBlobs(t.Context(), stage, strings.NewReader(test.data), files); (err == nil) != test.accept {
				t.Fatalf("export acceptance=%t: %v", test.accept, err)
			}
			if test.accept {
				info, err := os.Stat(stage)
				requireVerificationSuccess(t, err)
				if mode := info.Mode().Perm(); mode != 0755 {
					t.Fatalf("checkout directory mode = %o; a remapped Docker user needs read and search access", mode)
				}
			}
		})
	}
}

const offlineIsolationControl = `
test -r go.mod
test ! -e .git
test ! -e untracked-canary
test ! -e "$1"
test ! -S /var/run/docker.sock
test -z "${WHIRLWIND_TEST_OFFLINE_HOST_CANARY+x}"
test ! -w /etc/hosts
test ! -w /etc/resolv.conf
if (printf "changed\n" >> go.mod) 2>/dev/null; then exit 19; fi
if touch /checkout/write-canary 2>/dev/null; then exit 20; fi
if nc -w 1 192.0.2.1 443 </dev/null; then exit 21; fi
test -z "$(ip route)"
printf "private scratch\n" >/tmp/scratch-canary
printf "offline controls passed\n"
`
