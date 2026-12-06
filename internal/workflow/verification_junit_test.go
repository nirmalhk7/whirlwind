package workflow

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"whirlwind/internal/verification"
)

func TestIndependentJestCheckUsesRetainedJUnitForTestFirstEvidence(t *testing.T) {
	const old = `<testcase name="Existing test"/>`
	const fails = `<testcase name="New regression"><failure/></testcase>`
	const passes = `<testcase name="New regression"/>`
	baseline := retainJestFixture(t, old, 0, false)
	red := retainJestFixture(t, old+fails, 1, false)
	green := retainJestFixture(t, old+passes, 0, false)
	requireWorkflowSuccess(t, verification.StructuredTestFailureError(red))
	requireWorkflowSuccess(t, verification.RegressionEvidenceError(baseline, red, green))
}

func TestIndependentJestCheckRejectsChangedJUnitArtifact(t *testing.T) {
	red := retainJestFixture(t, `<testcase name="New regression"><failure/></testcase>`, 1, true)
	if verification.StructuredTestFailureError(red) == nil {
		t.Fatal("accepted a changed report as red evidence")
	}
}

func retainJestFixture(t *testing.T, cases string, exit int, tamper bool) verification.Result {
	t.Helper()
	root := t.TempDir()
	const reportPath = "reports/jest-junit.xml"
	location := "artifacts/000/" + reportPath
	report := []byte(`<testsuite name="Jest">` + cases + `</testsuite>`)
	for path, content := range map[string][]byte{
		"streams/000.stdout": []byte("Jest startup banner"),
		"streams/000.stderr": []byte("Jest diagnostic stream"),
		location:             report,
	} {
		path = filepath.Join(root, path)
		requireWorkflowSuccess(t, os.MkdirAll(filepath.Dir(path), 0700))
		requireWorkflowSuccess(t, os.WriteFile(path, content, 0600))
	}
	artifact := verification.CommandArtifact{Path: reportPath, Location: location, Kind: "file",
		SHA256: fmt.Sprintf("%x", sha256.Sum256(report)), Bytes: int64(len(report))}
	if tamper {
		requireWorkflowSuccess(t, os.WriteFile(filepath.Join(root, location), append(report, ' '), 0600))
	}
	command := verification.JobCommand{Environment: map[string]string{"JEST_JUNIT_OUTPUT_DIR": "reports"}, OutputPaths: []string{"reports"}}
	status := "pass"
	if exit != 0 {
		status = "fail"
	}
	run := &verificationRun{}
	result, err := run.retainRunnerResult(verification.JobManifest{Root: root, Commands: []verification.JobCommand{command}}, 0,
		verification.JobResult{Status: status, Result: verification.Result{ExitCode: &exit, Passed: exit == 0, Artifacts: []verification.CommandArtifact{artifact}}})
	if !tamper {
		requireWorkflowSuccess(t, err)
	}
	return result
}
