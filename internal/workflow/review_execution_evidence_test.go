package workflow

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	ctxengine "whirlwind/internal/context"
	"whirlwind/internal/model"
	"whirlwind/internal/store"
	"whirlwind/internal/verification"
	"whirlwind/prompts/agents"
)

const (
	reviewEvidenceResultFile     = "result.go"
	reviewEvidenceRegressionFile = "result_test.go"
	reviewEvidenceSARIFArg       = "--sarif"
	reviewEvidenceScannerName    = "qlty-check"
	reviewEvidenceRedAttempt     = "review-red-attempt"
	reviewEvidenceGreenAttempt   = "review-green-attempt"
)

func TestReviewEvidenceProjectionFitsDefaultContextAndRetainsHostProof(t *testing.T) {
	engine, task, repo := testEngine(t)
	ctx := context.Background()
	project, err := engine.Project(ctx, task.ProjectID)
	requireWorkflowSuccess(t, err)
	writeReviewEvidenceFixture(t, repo)

	plan := model.PlanSpecification{
		Objective:                "Return useful result",
		What:                     "Return true from Result with regression coverage. " + strings.Repeat("Keep the public API stable. ", 260),
		Why:                      "Consumers currently receive false",
		Benefit:                  "Consumers receive a usable result",
		Where:                    []string{reviewEvidenceResultFile, reviewEvidenceRegressionFile},
		AcceptanceCriteria:       []string{"Result returns true", "Regression test fails before the change and passes afterwards"},
		Scope:                    []string{"Change Result and add a regression test"},
		Exclusions:               []string{"Do not change unrelated tests"},
		Steps:                    []string{"Add the failing regression", "Implement Result", "Run the approved test"},
		RepositoryTestCommands:   [][]string{{"go", "test", "-json", "./..."}},
		RepositoryTestInventory:  "Configured: .whirlwind.yaml: go test -json ./...",
		RepositoryBuildInventory: "None configured: .whirlwind.yaml inspected",
		Requirements:             []model.Requirement{{ID: "REQ-RESULT", Outcome: "Result returns true", EvidenceMethod: "Run TestResult"}},
		Units:                    []model.Unit{{ID: "result", Objective: "Test first, implement Result, verify regression", Dependencies: []string{}, AllowedPaths: []string{reviewEvidenceResultFile, reviewEvidenceRegressionFile}}},
	}
	planDocument := RenderPlanDocument(plan)
	plan, err = ParsePlanDocument(planDocument)
	requireWorkflowSuccess(t, err)
	task.Plan = &plan
	task.PlanDocument = &model.PlanDocument{ApprovedHash: localPlanHash(planDocument)}
	task.PlanVersion = 1
	task.Worktree = repo
	task.VerificationID = "verification-review-context"
	task.Issue = model.Issue{Number: 3, Title: "Return true", Body: "Result must return true", State: "OPEN", Labels: []string{"whirlwind:ready"}, URL: "https://issues.example/APP-3"}
	step := &taskStep{Engine: engine, ctx: ctx, project: project, task: task}

	baseline := verification.Report{Passed: true, Results: []verification.Result{
		reviewEvidenceResult("test", []string{"go", "test", "-json", "./..."}, `{"Action":"pass"}`, ""),
		reviewEvidenceResult("plan-test-1", []string{"go", "test", "-json", "./..."}, `{"Action":"pass"}`, ""),
		reviewEvidenceResult("qlty-smells", []string{"qlty", "smells", "--all", reviewEvidenceSARIFArg}, reviewSarif(5), ""),
		reviewEvidenceResult(reviewEvidenceScannerName, []string{"qlty", "check", "--all", reviewEvidenceSARIFArg}, reviewSarif(7948), ""),
	}}
	current := verification.Report{Passed: true, Results: []verification.Result{
		reviewEvidenceResult("test", []string{"go", "test", "-json", "./..."}, strings.Repeat(`{"Action":"pass","Output":"fixture"}`+"\n", 28), "test-output-artifact"),
		reviewEvidenceResult("plan-test-1", []string{"go", "test", "-json", "./..."}, strings.Repeat(`{"Action":"pass","Output":"fixture"}`+"\n", 28), "plan-test-output-artifact"),
		reviewEvidenceResult("qlty-smells", []string{"qlty", "smells", "--all", reviewEvidenceSARIFArg}, reviewSarif(496), "smells-output-artifact"),
		reviewEvidenceResult(reviewEvidenceScannerName, []string{"qlty", "check", "--all", reviewEvidenceSARIFArg}, reviewSarif(4096), "qlty-output-artifact"),
		reviewEvidenceResult("diff", []string{"git", "diff", "--check", "base...HEAD"}, "", "diff-output-artifact"),
		reviewEvidenceResult("tracked-files-clean", []string{"git", "diff", "--exit-code"}, "", "tracked-output-artifact"),
		reviewEvidenceResult("index-clean", []string{"git", "diff", "--cached", "--exit-code"}, "", "index-output-artifact"),
	}}
	baseline.Results[0].Diagnostics = "jest baseline diagnostics\n" + strings.Repeat("PASS baseline suite\n", 270)
	current.Results[0].Diagnostics = "jest candidate diagnostics\n" + strings.Repeat("PASS candidate suite\n", 270)
	verificationRecord := struct {
		Provenance model.Provenance    `json:"provenance"`
		Stage      string              `json:"stage"`
		Report     verification.Report `json:"report"`
		Baseline   verification.Report `json:"baseline"`
	}{
		Provenance: model.Provenance{Task: task.ID, PlanVersion: task.PlanVersion, Head: "candidate-head", Base: "pinned-base", PolicyHash: project.PolicyHash, VerificationID: task.VerificationID},
		Stage:      "complete",
		Report:     current,
		Baseline:   baseline,
	}
	requireWorkflowSuccess(t, engine.Store.Put(ctx, "verification", task.VerificationID, verificationRecord, 0))
	storedBefore, err := engine.Store.Get(ctx, "verification", task.VerificationID)
	requireWorkflowSuccess(t, err)
	redArtifact, greenArtifact := saveReviewTDDArtifacts(t, engine.Store, ctx)
	_, redContentBefore, err := engine.Store.Artifact(ctx, redArtifact.ID)
	requireWorkflowSuccess(t, err)
	_, greenContentBefore, err := engine.Store.Artifact(ctx, greenArtifact.ID)
	requireWorkflowSuccess(t, err)
	redSnapshot, redProduction, redTests, redFiles, err := codingSnapshotManifest(ctx, repo)
	requireWorkflowSuccess(t, err)
	requireWorkflowSuccess(t, os.WriteFile(filepath.Join(repo, reviewEvidenceResultFile), []byte("package result\n\nfunc Result() bool {\n\treturn true\n}\n"), 0600))
	greenSnapshot, greenProduction, greenTests, greenFiles, err := codingSnapshotManifest(ctx, repo)
	requireWorkflowSuccess(t, err)
	if redTests != greenTests {
		t.Fatal("fixture TDD phases changed the test source")
	}
	commitReviewCode(t, repo)
	requireWorkflowSuccess(t, engine.Store.Put(ctx, "tdd_checks", "a-review-red", reviewTDDCheck(task, "red", false, reviewTDDIdentity{snapshot: redSnapshot, production: redProduction, tests: redTests}, redFiles, redArtifact.ID), 0))
	requireWorkflowSuccess(t, engine.Store.Put(ctx, "tdd_checks", "b-review-green", reviewTDDCheck(task, "green", true, reviewTDDIdentity{snapshot: greenSnapshot, production: greenProduction, tests: greenTests}, greenFiles, greenArtifact.ID), 0))

	evidence, err := step.reviewExecutionEvidence()
	requireWorkflowSuccess(t, err)
	prompt, err := agents.Render("review.md", map[string]string{
		"Plan":         step.approvedPlanPrompt(),
		"Requirements": jsonText(plan.Requirements),
		"Previous":     "[]",
		"Diff":         reviewFixtureDiff(t, ctx, repo),
		"Evidence":     evidence,
		"Source":       jsonText(task.Issue),
	})
	requireWorkflowSuccess(t, err)
	prompt += step.reviewCheckInstructions()
	pack, err := (ctxengine.Index{Commit: "candidate-head", Files: map[string]ctxengine.Entry{}}).Pack(ctxengine.PackRequest{
		Required:   prompt,
		Role:       "review",
		PolicyHash: project.PolicyHash,
	})
	if err != nil {
		t.Fatalf("host evidence and review prompt must fit the unchanged default context allowance: prompt_bytes=%d limit=%d: %v", len(prompt), ctxengine.DefaultInputAllowance, err)
	}
	if pack.EstimatedTokens > ctxengine.DefaultInputAllowance {
		t.Fatalf("packed review prompt exceeds default: %d > %d", pack.EstimatedTokens, ctxengine.DefaultInputAllowance)
	}
	for _, required := range []string{
		"REQ-RESULT", reviewEvidenceScannerName, `"command":["qlty","check","--all","--sarif"]`,
		`"exit_code":0`, `"passed":true`, `"output_artifact":"qlty-output-artifact"`,
		`"execution_id":"execution-qlty-check"`, `"cleanup_verified":true`,
		`"phase":"red"`, `"phase":"green"`, redArtifact.ID, greenArtifact.ID,
		"full output retained in host artifact", "jest baseline diagnostics", "jest candidate diagnostics", "test-first diagnostics",
	} {
		if !strings.Contains(pack.Prompt, required) {
			t.Errorf("projected review evidence omitted %q", required)
		}
	}
	storedAfter, err := engine.Store.Get(ctx, "verification", task.VerificationID)
	requireWorkflowSuccess(t, err)
	if string(storedAfter.Data) != string(storedBefore.Data) {
		t.Fatal("review prompt projection mutated the stored verification report")
	}
	for _, artifact := range []struct {
		id      string
		content []byte
	}{{redArtifact.ID, redContentBefore}, {greenArtifact.ID, greenContentBefore}} {
		_, contentAfter, err := engine.Store.Artifact(ctx, artifact.id)
		requireWorkflowSuccess(t, err)
		if !bytes.Equal(contentAfter, artifact.content) {
			t.Fatalf("host TDD artifact %s changed in storage", artifact.id)
		}
	}
}

func writeReviewEvidenceFixture(t *testing.T, repo string) {
	t.Helper()
	for name, content := range map[string]string{
		reviewEvidenceResultFile:     "package result\n\nfunc Result() bool {\n\treturn false\n}\n",
		reviewEvidenceRegressionFile: "package result\n\nimport \"testing\"\n\nfunc TestResult(t *testing.T) {\n\tif !Result() {\n\t\tt.Fatal(\"Result must return true\")\n\t}\n}\n",
	} {
		if err := os.WriteFile(filepath.Join(repo, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"add", reviewEvidenceResultFile, reviewEvidenceRegressionFile}, {"commit", "-m", "review evidence fixture"}} {
		command := exec.Command("git", append([]string{"-C", repo}, args...)...)
		command.Env = append(os.Environ(), "GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com", "GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com")
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s: %v", args, output, err)
		}
	}
}

func commitReviewCode(t *testing.T, repo string) {
	t.Helper()
	command := exec.Command("git", "-C", repo, "add", reviewEvidenceResultFile)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("git add review candidate: %s: %v", output, err)
	}
	command = exec.Command("git", "-C", repo, "commit", "-m", "implement result")
	command.Env = append(os.Environ(), "GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com", "GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("git commit review candidate: %s: %v", output, err)
	}
}

func reviewFixtureDiff(t *testing.T, ctx context.Context, repo string) string {
	t.Helper()
	return runFixtureCommand(t, ctx, repo, "git", "diff", "HEAD~2..HEAD")
}

func runFixtureCommand(t *testing.T, ctx context.Context, repo, name string, args ...string) string {
	t.Helper()
	command := exec.CommandContext(ctx, name, append([]string{"-C", repo}, args...)...)
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v: %s: %v", name, args, output, err)
	}
	return string(output)
}

func reviewEvidenceResult(name string, command []string, output, artifact string) verification.Result {
	code := 0
	result := verification.Result{
		Runtime: verification.RuntimeIdentity{ExecutionID: "execution-" + name, Generation: 1, Kind: "openshell", SandboxName: "sandbox-" + name, SandboxID: "sandbox-id-" + name, GatewayName: "whirlwind-test-local", GatewayEndpoint: "http://127.0.0.1:8080", Workspace: "default", CleanupVerified: true},
		Command: command, TimeoutSeconds: 600, StartedAt: "2026-11-07T00:00:00Z", FinishedAt: "2026-11-07T00:00:01Z",
		ExitCode: &code, Name: name, Passed: true, Output: output, OutputArtifact: artifact, DurationMS: 1000,
	}
	return result
}

func reviewSarif(size int) string {
	base := `{"version":"2.1.0","runs":[{"tool":{"driver":{"name":"qlty","rules":[]}},"results":[]}]}`
	if len(base) >= size {
		return base
	}
	return strings.TrimSuffix(base, "}") + `,"diagnostic":"` + strings.Repeat("x", size-len(base)-17) + `"}]}`
}

func saveReviewTDDArtifacts(t *testing.T, database *store.Store, ctx context.Context) (model.Artifact, model.Artifact) {
	t.Helper()
	if err := database.Put(ctx, "sessions", reviewEvidenceRedAttempt, map[string]string{"id": reviewEvidenceRedAttempt}, 0); err != nil {
		t.Fatal(err)
	}
	if err := database.Put(ctx, "sessions", reviewEvidenceGreenAttempt, map[string]string{"id": reviewEvidenceGreenAttempt}, 0); err != nil {
		t.Fatal(err)
	}
	redOutput := strings.Repeat("=== RUN   TestResult\n--- FAIL: TestResult (0.00s)\n", 80)
	greenOutput := strings.Repeat("=== RUN   TestResult\n--- PASS: TestResult (0.00s)\n", 80)
	red, err := database.Capture(ctx, reviewEvidenceRedAttempt, "tdd_check:test", "text/plain", []byte(redOutput), 4096, false)
	if err != nil {
		t.Fatal(err)
	}
	green, err := database.Capture(ctx, reviewEvidenceGreenAttempt, "tdd_check:test", "text/plain", []byte(greenOutput), 4096, false)
	if err != nil {
		t.Fatal(err)
	}
	return red, green
}

type reviewTDDIdentity struct{ snapshot, production, tests string }

func reviewTDDCheck(task model.ExecutionPlan, phase string, passed bool, identity reviewTDDIdentity, files map[string]string, artifact string) tddCheck {
	exit := 1
	if passed {
		exit = 0
	}
	return tddCheck{
		RawResult: &verification.Result{Command: []string{"go", "test", "-json", "./..."}, ExitCode: &exit, Name: "test", Passed: passed, OutputArtifact: artifact, Diagnostics: "test-first diagnostics\n" + strings.Repeat("Assertion details\n", 6800)},
		Files:     files, Task: task.ID, Unit: "result", PlanVersion: task.PlanVersion, CheckID: "test", Passed: passed,
		Phase: phase, Snapshot: identity.snapshot, Production: identity.production, Tests: identity.tests, AttemptID: artifact,
		OutputArtifact: artifact, At: "2026-11-07T00:00:00Z",
	}
}

func TestReviewOutputExcerptRetainsBoundedHeadAndTail(t *testing.T) {
	output := strings.Repeat("head", 400) + "diagnostic-tail"
	excerpt := reviewOutputExcerpt(output)
	if len(excerpt) > 1100 || !strings.HasPrefix(excerpt, "head") || !strings.HasSuffix(excerpt, "diagnostic-tail") {
		t.Fatalf("review output excerpt must preserve bounded head and tail: bytes=%d excerpt=%q", len(excerpt), excerpt)
	}
	if !strings.Contains(excerpt, "full output retained in host artifact") {
		t.Fatalf("review output excerpt must reference complete host evidence: %q", excerpt)
	}
}

func TestReviewSnapshotFitsNoisyChecksUsingStoredEvidenceReferences(t *testing.T) {
	e, task, repo := testEngine(t)
	ctx := t.Context()
	project, err := e.Project(ctx, task.ProjectID)
	requireWorkflowSuccess(t, err)
	project.Policy.ContextInputTokens = 12000
	task.Worktree = repo
	task.Base = submissionGit(t, repo, "rev-parse", "HEAD")
	task.Plan = &model.PlanSpecification{
		Objective:    "Verify the result",
		Requirements: []model.Requirement{{ID: "REQ-RESULT", Outcome: "Result is correct", EvidenceMethod: "Check the candidate"}},
	}
	task.VerificationID = "noisy-review"
	var checks []verification.Result
	for _, name := range []string{"regression", "lint", "build", "typecheck"} {
		r := reviewEvidenceResult(name, []string{"/usr/bin/true"}, strings.Repeat("retained check output\n", 400), name+"-artifact")
		r.Diagnostics = strings.Repeat("retained check diagnostics\n", 400)
		checks = append(checks, r)
	}
	report := verification.Report{Passed: true, Results: checks}
	requireWorkflowSuccess(t, e.Store.Put(ctx, "verification", task.VerificationID, map[string]any{"report": report, "baseline": report}, 0))
	prior := model.Review{
		Summary:      "Earlier review produced verbose evidence.",
		Requirements: []model.RequirementResult{{ID: "REQ-RESULT", Status: "fail", Explanation: strings.Repeat("retained prior rationale\n", 800)}},
		Findings:     []model.Finding{{ID: "prior-blocker", Blocking: true, File: "result.txt", Message: "Keep this open finding in the handoff."}},
	}
	requireWorkflowSuccess(t, e.Store.Put(ctx, "reviews", task.ID+":1:1", prior, 0))
	step := &taskStep{Engine: e, ctx: ctx, task: task, project: project}
	snapshot, err := step.reviewSnapshot()
	requireWorkflowSuccess(t, err)
	prompt := snapshot.Prompt + step.reviewCheckInstructions()
	if _, err := (ctxengine.Index{Commit: snapshot.Commit}).Pack(ctxengine.PackRequest{Required: prompt, Role: "review", MaxInputTokens: project.Policy.ContextInputTokens}); err != nil {
		t.Fatalf("review cannot start with verbose tool logs: prompt bytes=%d, %v", len(prompt), err)
	}
	for _, required := range []string{"REQ-RESULT", "regression-artifact", "typecheck-artifact", "prior-blocker", "Keep this open finding", `"passed":true`} {
		if !strings.Contains(prompt, required) {
			t.Fatalf("compact review omitted %q", required)
		}
	}
}
