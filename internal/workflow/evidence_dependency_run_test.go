package workflow

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
	"whirlwind/internal/verification"
)

func TestIssueVerificationRequiresStableDeclaredDependencies(t *testing.T) {
	change := func(path string) error { return os.WriteFile(path, []byte("inert-after"), 0600) }
	for _, test := range []struct {
		name    string
		missing bool
		dirty   bool
		mutate  func(string) error
	}{
		{name: "stable"},
		{name: "changed during check", mutate: change},
		{name: "removed during check", mutate: os.Remove},
		{name: "unavailable before execution even if restored", missing: true, mutate: change},
		{name: "changed on an ineligible worktree", dirty: true, mutate: change},
	} {
		t.Run(test.name, func(t *testing.T) {
			e, task, repo := testEngine(t)
			t.Setenv("WHIRLWIND_EXECUTION_LAUNCHER", "")
			ctx := t.Context()
			task.Worktree = repo
			const dependency = "fixture.lock"
			path := filepath.Join(repo, dependency)
			requireWorkflowSuccess(t, os.WriteFile(filepath.Join(repo, ".git", "info", "exclude"), []byte("/"+dependency+"\n"), 0600))
			if !test.missing {
				requireWorkflowSuccess(t, os.WriteFile(path, []byte("inert-before"), 0600))
			}
			if test.dirty {
				requireWorkflowSuccess(t, os.WriteFile(filepath.Join(repo, "untracked"), []byte("inert"), 0600))
			}
			optional := false
			checks := []model.Check{
				{Name: "fixture", Command: []string{"/usr/bin/true"}, Required: &optional, Reusable: true, FreshnessSeconds: 60, ReuseDependencyFiles: []string{dependency}},
				{Name: "mandatory", Command: []string{"/usr/bin/true"}},
			}
			policy := model.Policy{Checks: checks}
			verify := func(mutate func(string) error, wantPass bool, wantCache int) {
				t.Helper()
				run, err := e.startVerification(ctx, model.Project{Policy: policy}, &task)
				requireWorkflowSuccess(t, err)
				calls := 0
				report, err := run.runIssueChecks(policy, checks, nil, func(check model.Check) (verification.Result, error) {
					calls++
					if check.Name == "fixture" && mutate != nil {
						requireWorkflowSuccess(t, mutate(path))
					}
					zero := 0
					return verification.Result{Name: check.Name, Command: check.Command, Passed: true, ExitCode: &zero, FinishedAt: time.Now().UTC().Format(time.RFC3339Nano)}, nil
				})
				requireWorkflowSuccess(t, err)
				if calls != len(checks) || report.Passed != wantPass || len(report.Results) != len(checks) {
					t.Fatalf("unexpected fresh verification report: calls=%d report=%+v", calls, report)
				}
				report = verification.CompareBaselineForChecks(verification.Report{}, report, checks)
				finishErr := run.finish(report, report, nil)
				row, err := e.Store.Get(ctx, "verification", run.id)
				requireWorkflowSuccess(t, err)
				saved, err := store.Decode[flightVerification](row)
				requireWorkflowSuccess(t, err)
				wantStage := "complete"
				if !wantPass {
					wantStage = "failed"
					if !strings.Contains(saved.Report.Results[0].Error, "declared dependency inputs") {
						t.Fatalf("missing reason in retained result: %+v", saved.Report.Results[0])
					}
				}
				if saved.Stage != wantStage || saved.Report.Passed != wantPass || (finishErr == nil) != wantPass {
					t.Fatalf("unexpected retained verification outcome: stage=%s passed=%v err=%v", saved.Stage, saved.Report.Passed, finishErr)
				}
				cache, err := e.Store.List(ctx, "check_cache")
				requireWorkflowSuccess(t, err)
				if len(cache) != wantCache {
					t.Fatalf("cache records = %d, want %d", len(cache), wantCache)
				}
			}

			if test.mutate == nil {
				verify(nil, true, 1)
				return
			}
			verify(test.mutate, false, 0)
			requireWorkflowSuccess(t, change(path))
			wantCache := 1
			if test.dirty {
				wantCache = 0
			}
			verify(nil, true, wantCache)
		})
	}
}
