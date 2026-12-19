package workflow

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"whirlwind/internal/execution"
	"whirlwind/internal/model"
	"whirlwind/internal/provider"
	"whirlwind/internal/store"
	"whirlwind/internal/testutil/openshell"
	"whirlwind/internal/verification"
)

const codingSARIF = `{"version":"2.1.0","runs":[{"tool":{"driver":{"name":"qlty","version":"fixture","semanticVersion":"1.0.0"}},"invocations":[{"executionSuccessful":true}],"results":[%s]}]}`
const syntheticPreCheckFailure = "synthetic pre-check failure"

func cleanCodingQltyScan(_ context.Context, _ string, check model.Check, _ execution.Profile, _ runtimeCheckOwner) (verification.Result, error) {
	return codingFixtureResult(check, "", 0), nil
}

func codingFixtureResult(check model.Check, finding string, code int) verification.Result {
	result := verification.Result{Name: check.Name, Command: check.Command, Output: fmt.Sprintf(codingSARIF, finding), Passed: code == 0, ExitCode: &code}
	if code != 0 {
		result.Error = fmt.Sprintf("exit status %d", code)
	}
	return result
}

func TestCodingQltyGatesBackgroundReview(t *testing.T) {
	for _, tc := range []struct {
		name, problem, wantError string
		coderCalls               int
		review                   bool
	}{
		{name: "existing_only", coderCalls: 1, review: true},
		{name: "fixed", problem: "fixed", coderCalls: 2, review: true},
		{name: "bounded_retry", problem: "novel", coderCalls: 2, wantError: "remediation exhausted"},
		{name: "pre_command_failure", problem: "pre-command", coderCalls: 0, wantError: syntheticPreCheckFailure},
		{name: "pre_test_baseline", problem: "pre-test-baseline", coderCalls: 1, review: true},
		{name: "pre_test_baseline_retry", problem: "pre-test-baseline-post-command", coderCalls: 2, review: true},
		{name: "pre_test_baseline_persistent_post_failure", problem: "pre-test-baseline-persistent-post-command", coderCalls: 2, wantError: "remediation exhausted"},
		{name: "baseline_scan_failure", problem: "baseline", coderCalls: 0, wantError: "scan pinned base"},
		{name: "pre_scan_failure", problem: "pre", coderCalls: 0, wantError: "before Coding"},
		{name: "post_command_repaired", problem: "post-command", coderCalls: 2, review: true},
		{name: "post_scan_failure", problem: "post", coderCalls: 1, wantError: "after Coding"},
		{name: "missing_configuration", problem: "missing", coderCalls: 0, wantError: "configuration missing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testCodingQltyDispatch(t, tc.problem, tc.wantError, tc.coderCalls, tc.review)
		})
	}
}

func testCodingQltyDispatch(t *testing.T, problem, wantError string, coderCalls int, review bool) {
	t.Helper()
	ctx := t.Context()
	if review && runtime.GOOS == "darwin" {
		// This control stops at the review queue and uses an in-process
		// adapter. Its fake launcher still needs to run the fixture checks.
		runner := openshell.Install(t)
		runner.EnableCommandExecution()
		t.Setenv("WHIRLWIND_OPENSHELL_CLI", runner.Binary)
	}
	e, task, repo := testEngine(t)
	preserved := filepath.Join(repo, ".qlty", "results", "pre-existing")
	requireWorkflowSuccess(t, os.MkdirAll(filepath.Dir(preserved), 0700))
	requireWorkflowSuccess(t, os.WriteFile(preserved, []byte("project-owned"), 0600))
	if problem == "missing" {
		submissionGit(t, repo, "rm", ".qlty/qlty.toml")
	}
	requireWorkflowSuccess(t, os.WriteFile(filepath.Join(repo, "existing.txt"), []byte("existing"), 0600))
	submissionGit(t, repo, "add", "existing.txt")
	submissionGit(t, repo, "commit", "-m", "Add fixture baseline")
	p, err := e.Project(ctx, task.ProjectID)
	requireWorkflowSuccess(t, err)
	task = approveCheckpointPlan(t, e, p, task, []model.Unit{{ID: "one", Objective: "Create result", AllowedPaths: []string{resultFile}}})
	var coders, reviewers, scans int
	var events, scannerWorkspaces []string
	var sourcePath, sourceSession string
	e.codingHookRunner = func(_ context.Context, profile execution.Profile, _ model.Policy, _ model.AgentHookChecks, before bool) error {
		if profile.CWD == "" {
			t.Error("checks lack a workspace")
		}
		if before {
			events = append(events, "pre")
			if problem == "pre-command" {
				return errors.Join(&execution.CodingTestBaseline{Diagnostics: "paired test diagnostic"}, errors.New(syntheticPreCheckFailure))
			}
			if strings.HasPrefix(problem, "pre-test-baseline") {
				return &execution.CodingTestBaseline{Diagnostics: "COVERAGE-START-SENTINEL\n" + strings.Repeat("coverage-only output ", 300) + "\nFAIL TestKeepsExistingOutput: expected \"ok\", got \"broken\""}
			}
		} else {
			events = append(events, "post")
			if (problem == "post-command" && coders == 1) || (problem == "pre-test-baseline-post-command" && coders == 1) || problem == "pre-test-baseline-persistent-post-command" && coders > 0 {
				return fmt.Errorf("synthetic post-check failure")
			}
		}
		return nil
	}
	e.codingCheckRunner = func(_ context.Context, cwd string, check model.Check, profile execution.Profile, _ runtimeCheckOwner) (verification.Result, error) {
		scans++
		scannerWorkspaces = append(scannerWorkspaces, cwd)
		generated := filepath.Join(cwd, ".qlty", "results")
		requireWorkflowSuccess(t, os.MkdirAll(generated, 0700))
		requireWorkflowSuccess(t, os.WriteFile(filepath.Join(generated, "test-output"), []byte("scanner owned"), 0600))
		events = append(events, "qlty")
		if !slices.Contains(check.Command, "--no-fix") || !slices.Contains(check.Command, "--all") || !profile.ReadOnly {
			t.Error("Coding scan was not a read-only full scan")
		}
		if problem == "baseline" && scans == 1 || problem == "pre" && scans == 2 || problem == "post" && coders > 0 {
			return codingFixtureResult(check, "", 2), nil
		}
		const finding = `{"ruleId":"fixture","message":{"text":"synthetic issue"},"locations":[{"physicalLocation":{"artifactLocation":{"uri":"%s"}}}]}`
		findings := fmt.Sprintf(finding, "existing.txt")
		if data, _ := os.ReadFile(filepath.Join(cwd, resultFile)); string(data) == "regression" {
			findings += "," + fmt.Sprintf(finding, resultFile)
		}
		return codingFixtureResult(check, findings, 1), nil
	}
	e.Adapter = func(model.Provider) provider.Adapter {
		return connectionAdapterFunc(func(ctx context.Context, input provider.Input, hooks provider.Hooks) (provider.Output, error) {
			switch input.Role {
			case "code":
				coders++
				events = append(events, "coder")
				if strings.HasPrefix(problem, "pre-test-baseline") && coders == 1 && (!strings.Contains(input.Prompt, "untrusted test output") || !strings.Contains(input.Prompt, "TestKeepsExistingOutput") || !strings.Contains(input.Prompt, `expected "ok", got "broken"`) || strings.Contains(input.Prompt, "COVERAGE-START-SENTINEL")) {
					t.Errorf("Coding did not receive the failing baseline assertion: %q", input.Prompt)
				}
				if coders == 1 {
					sourcePath, sourceSession = input.CWD, "original-coder"
				}
				if problem == "fixed" && coders == 2 {
					if !strings.HasPrefix(input.Prompt, "Repair only") || !strings.Contains(input.Prompt, resultFile) || strings.Contains(input.Prompt, "existing.txt") {
						t.Errorf("repair did not receive focused new-finding evidence: %q", input.Prompt)
					}
					previous, err := os.ReadFile(filepath.Join(input.CWD, resultFile))
					if err != nil || string(previous) != "regression" || input.CWD != sourcePath || input.SessionID != sourceSession {
						t.Errorf("repair did not resume the original candidate and ACP session: state=%q err=%v path=%s session=%q", previous, err, input.CWD, input.SessionID)
					}
				}
				if problem == "post-command" && coders == 2 && (!strings.HasPrefix(input.Prompt, "Repair only") || !strings.Contains(input.Prompt, "synthetic post-check failure")) {
					t.Errorf("repair did not receive only failing-check evidence: %q", input.Prompt)
				}
				if strings.Contains(problem, "pre-test-baseline-") && coders == 2 && (!strings.HasPrefix(input.Prompt, "Repair only") || !strings.Contains(input.Prompt, "synthetic post-check failure") || !strings.Contains(input.Prompt, "TestKeepsExistingOutput") || !strings.Contains(input.Prompt, `expected "ok", got "broken"`) || strings.Count(input.Prompt, "TestKeepsExistingOutput") != 1) {
					t.Errorf("repair prompt omitted baseline assertion or post-coding failure: %q", input.Prompt)
				}
				if problem == "novel" || problem == "fixed" && coders == 1 {
					err := os.WriteFile(filepath.Join(input.CWD, resultFile), []byte("regression"), 0600)
					return provider.Output{Text: "done", SessionID: sourceSession}, err
				}
			case "review":
				reviewers++
			}
			return (fakeAgent{9}).Run(ctx, input, hooks)
		})
	}
	var saved model.ExecutionPlan
	if review {
		e.dispatch(ctx)
		e.background.Wait()
		saved, _ = localStoredTask(t, e, task.ID)
	} else {
		schedulerCtx, stop := startQltyScheduler(t, e)
		saved = waitQltySchedulerTask(t, schedulerCtx, e, task.ID, func(task model.ExecutionPlan) bool {
			return task.Stage == "error" || task.Stage == "review"
		})
		waitQltySchedulerCycle(t, schedulerCtx)
		stop()
	}
	if coders != coderCalls || reviewers != 0 {
		t.Fatalf("launches after Coding: coder=%d reviewer=%d, want coder=%d reviewer=0; stage=%s error=%s", coders, reviewers, coderCalls, saved.Stage, saved.Error)
	}
	if problem == "fixed" {
		want := []string{"pre", "qlty", "qlty", "coder", "post", "qlty", "pre", "qlty", "coder", "post", "qlty"}
		if len(events) < len(want) || !slices.Equal(events[:len(want)], want) {
			t.Fatalf("expected each coder call to be enclosed by host checks, got %v", events)
		}
	}
	if problem == "pre-command" && !slices.Equal(events, []string{"pre"}) {
		t.Fatalf("pre-check failure ran a scanner or a coder: %v", events)
	}
	if strings.HasPrefix(problem, "pre-test-baseline") {
		if !slices.Contains(events, "post") {
			t.Fatalf("baseline failure bypassed the mandatory post-coding gate: events=%v", events)
		}
		attempts, err := e.Store.List(ctx, "sessions")
		requireWorkflowSuccess(t, err)
		found := false
		for _, row := range attempts {
			attempt, err := store.Decode[model.Attempt](row)
			requireWorkflowSuccess(t, err)
			if attempt.Role != "code" || attempt.PromptArtifact == "" {
				continue
			}
			_, content, err := e.Store.Artifact(ctx, attempt.PromptArtifact)
			requireWorkflowSuccess(t, err)
			if strings.Contains(string(content), "TestKeepsExistingOutput") && strings.Contains(string(content), `expected "ok", got "broken"`) {
				found = true
			}
		}
		if !found {
			t.Fatal("persisted Coding attempt evidence omitted the failing baseline assertion")
		}
	}
	reports, err := e.Store.List(ctx, "coding_qlty_scans")
	requireWorkflowSuccess(t, err)
	wantReports := scans
	if problem == "missing" {
		wantReports++
	}
	if len(reports) != wantReports {
		t.Fatalf("persisted scans = %d, analyzer calls = %d", len(reports), scans)
	}
	if data, err := os.ReadFile(preserved); err != nil || string(data) != "project-owned" {
		t.Fatalf("Qlty cleanup altered existing project data: %q %v", data, err)
	}
	for _, cwd := range scannerWorkspaces {
		if _, err := os.Stat(cwd); !os.IsNotExist(err) {
			t.Fatalf("owned scanner checkout remains after evidence persistence: %s: %v", cwd, err)
		}
	}
	if problem != "missing" {
		if _, err := os.Stat(filepath.Join(repo, ".qlty", "qlty.toml")); err != nil {
			t.Fatalf("the project lost its tracked analyzer configuration: %v", err)
		}
	}
	for _, report := range reports {
		evidence, err := store.Decode[map[string]any](report)
		requireWorkflowSuccess(t, err)
		if evidence["plan_id"] != task.ID || evidence["tree"] == "" || evidence["commit"] == "" || evidence["result"] == nil {
			t.Fatalf("incomplete stored Qlty provenance: %s", report.Data)
		}
	}
	if review {
		// The legacy verification stage is macOS-only. On Linux require that
		// both Coding scans succeeded and the workflow reached that verifier.
		if runtime.GOOS != "darwin" && saved.Stage == "repair" && strings.Contains(saved.Error, "execution requires macOS") && scans >= 3 {
			return
		}
		if saved.Stage != "review" {
			t.Fatalf("successful Qlty control did not reach the review queue: %s: %s", saved.Stage, saved.Error)
		}
		return
	}
	if saved.Stage != "error" || saved.ResumeStage != "coding" || !strings.Contains(saved.Error, wantError) {
		t.Fatalf("Coding gate did not pause workflow: stage=%s resume=%s error=%q", saved.Stage, saved.ResumeStage, saved.Error)
	}
	if problem == "novel" && scans != 5 {
		t.Fatalf("expected one pinned baseline and one pre/post scan per Coding attempt, got %d scans", scans)
	}
	code, reviewAttempts := qltySchedulerAttempts(t, e, task.ID)
	if len(reviewAttempts) != 0 || len(code) != coderCalls {
		t.Fatalf("unexpected scheduler attempts: code=%d review=%d", len(code), len(reviewAttempts))
	}
}
