package workflow

import (
	"context"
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
	"whirlwind/internal/verification"
)

const codingSARIF = `{"version":"2.1.0","runs":[{"tool":{"driver":{"name":"qlty","version":"fixture","semanticVersion":"1.0.0"}},"invocations":[{"executionSuccessful":true}],"results":[%s]}]}`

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
		{name: "baseline_scan_failure", problem: "baseline", coderCalls: 0, wantError: "scan pinned base"},
		{name: "pre_scan_failure", problem: "pre", coderCalls: 0, wantError: "before Coding"},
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
	e, task, repo := testEngine(t)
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
	e.codingCheckRunner = func(_ context.Context, cwd string, check model.Check, profile execution.Profile, _ runtimeCheckOwner) (verification.Result, error) {
		scans++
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
				if problem == "novel" || problem == "fixed" && coders == 1 {
					err := os.WriteFile(filepath.Join(input.CWD, resultFile), []byte("regression"), 0600)
					return provider.Output{Text: "done"}, err
				}
			case "review":
				reviewers++
			}
			return (fakeAgent{9}).Run(ctx, input, hooks)
		})
	}
	e.dispatch(ctx)
	e.background.Wait()
	saved, _ := localStoredTask(t, e, task.ID)
	if coders != coderCalls || reviewers != 0 {
		t.Fatalf("launches after Coding: coder=%d reviewer=%d, want coder=%d reviewer=0; stage=%s error=%s", coders, reviewers, coderCalls, saved.Stage, saved.Error)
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
	if saved.Stage != "paused" || saved.ResumeStage != "coding" || !strings.Contains(saved.Error, wantError) {
		t.Fatalf("Coding gate did not pause workflow: stage=%s resume=%s error=%q", saved.Stage, saved.ResumeStage, saved.Error)
	}
	if problem == "novel" && scans != 5 {
		t.Fatalf("expected one pinned baseline and one pre/post scan per Coding attempt, got %d scans", scans)
	}
	e.dispatch(ctx)
	e.background.Wait()
	if reviewers != 0 || coders != coderCalls {
		t.Fatalf("paused task still dispatched: coder=%d reviewer=%d", coders, reviewers)
	}
}
