package workflow

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"whirlwind/internal/model"
	"whirlwind/internal/provider"
	"whirlwind/internal/store"
	"whirlwind/internal/verification"
)

func TestSchedulerDispatchesNativeReviewerOnlyAfterQltyGate(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("native ACP and verifier require macOS")
	}
	for _, tc := range []struct {
		variant  string
		attempts int
		blocker  string
	}{
		{variant: "clean", attempts: 1},
		{variant: "qlty-fixed", attempts: 2},
		{variant: "interrupted-test-first", attempts: 2},
		{variant: "qlty-persistent", attempts: 2, blocker: "remediation exhausted"},
		{variant: "qlty-error", attempts: 1, blocker: "after Coding"},
	} {
		t.Run(tc.variant, func(t *testing.T) {
			testNativeQltyScheduler(t, tc.variant, tc.attempts, tc.blocker)
		})
	}
}

func testNativeQltyScheduler(t *testing.T, variant string, attempts int, blocker string) {
	t.Helper()
	e, idea := approvedIdeaPlannerFixture(t)
	scanner := schedulerQltyFixture(t, variant == "qlty-error")
	e, plan, project := nativeCodingPlanWithScanner(t, e, idea, nil, nil, false, scanner, nativeCodingSource)
	e.Adapter = func(selected model.Provider) provider.Adapter {
		selected.Command = append(slices.Clone(selected.Command), variant)
		return provider.ProcessAdapter{Provider: selected}
	}
	ctx, stop := startQltyScheduler(t, e)
	task := waitQltySchedulerTask(t, ctx, e, plan.ID, func(task model.ExecutionPlan) bool {
		return task.Stage == "error" || task.ReviewID != ""
	})
	if blocker != "" {
		// Allow a subsequent dispatch cycle to see the blocked plan.
		waitQltySchedulerCycle(t, ctx)
	}
	stop()
	code, reviewers := qltySchedulerAttempts(t, e, plan.ID)
	if len(code) != attempts {
		t.Fatalf("Coding invocations = %d, expected %d: %v", len(code), attempts, nativeCodingFailures(code))
	}
	if blocker != "" {
		if task.Stage != "error" || !strings.Contains(task.Error, blocker) || len(reviewers) != 0 {
			t.Fatalf("blocked plan escaped to Reviewer: stage=%s error=%q reviews=%v", task.Stage, task.Error, reviewers)
		}
		return
	}
	if len(reviewers) != 1 || !reviewers[0].Finished || reviewers[0].Success == nil || !*reviewers[0].Success || task.ReviewID == "" {
		t.Fatalf("expected one completed native Reviewer invocation, got %v; plan=%s %q", reviewers, task.Stage, task.Error)
	}
	reviewer := reviewers[0]
	assertCodingRuntimeStopped(t, reviewer)
	tree := submissionGit(t, task.Worktree, nativeCodingFixtureRevParse, nativeCodingFixtureHeadTree)
	if reviewed := submissionGit(t, reviewer.CWD, nativeCodingFixtureRevParse, nativeCodingFixtureHeadTree); reviewed != tree {
		t.Fatalf("Reviewer tree %s differs from integrated tree %s", reviewed, tree)
	}
	if variant == "interrupted-test-first" && (code[1].Stage != "repair") {
		t.Fatalf("test-first recovery did not dispatch a Coding repair: %+v", code[1])
	}
	assertNativeQltyScanOrder(t, project, task, code, reviewer, tree)
}

func schedulerQltyFixture(t *testing.T, crash bool) model.Check {
	t.Helper()
	const finding = `{"ruleId":"fixture","message":{"text":"synthetic note finding"},"locations":[{"physicalLocation":{"artifactLocation":{"uri":"src/result-notes.md"}}}]}`
	failure := "printf '%s\\n' '" + strings.ReplaceAll(codingSARIF, "%s", finding) + "'\n  exit 1"
	if crash {
		failure = "printf '%s\\n' 'synthetic scanner failure' >&2\n  exit 2"
	}
	return guardedQltyFixtureCheck(t, `if [ "${2:-}" = "--all" ] && [ -f src/result-notes.md ] &&
    IFS= read -r marker < src/result-notes.md && [ "$marker" = "synthetic qlty marker" ]; then
  `+failure+"\nfi\n")
}

func startQltyScheduler(t *testing.T, e *Engine) (context.Context, func()) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	t.Cleanup(cancel)
	settings := e.settings(ctx)
	settings.Ideation.Cron = ""
	row, err := e.Store.Get(ctx, "settings", "global")
	requireWorkflowSuccess(t, err)
	requireWorkflowSuccess(t, e.Store.Put(ctx, "settings", "global", settings, row.Version))
	done := make(chan struct{})
	go func() { e.Run(ctx); close(done) }()
	stop := func() { cancel(); <-done }
	t.Cleanup(stop)
	return ctx, stop
}

func waitQltySchedulerCycle(t *testing.T, ctx context.Context) {
	t.Helper()
	select {
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	case <-time.After(2200 * time.Millisecond):
	}
}

func waitQltySchedulerTask(t *testing.T, ctx context.Context, e *Engine, id string, ready func(model.ExecutionPlan) bool) model.ExecutionPlan {
	t.Helper()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		task, _, err := loadStepInput(ctx, e.Store, id)
		if err == nil && ready(task) {
			return task
		}
		select {
		case <-ctx.Done():
			t.Fatalf("scheduler did not reach the expected handoff: stage=%s error=%q (%v)", task.Stage, task.Error, ctx.Err())
		case <-ticker.C:
		}
	}
}

func qltySchedulerAttempts(t *testing.T, e *Engine, id string) (code, reviewers []model.Attempt) {
	t.Helper()
	rows, err := e.Store.List(t.Context(), "sessions")
	requireWorkflowSuccess(t, err)
	for _, row := range rows {
		attempt, err := store.Decode[model.Attempt](row)
		requireWorkflowSuccess(t, err)
		if attempt.Task != id {
			continue
		}
		switch attempt.Role {
		case "code":
			code = append(code, attempt)
		case "review":
			reviewers = append(reviewers, attempt)
		}
	}
	slices.SortFunc(code, func(a, b model.Attempt) int { return compareQltySchedulerTime(t, a.StartedAt, b.StartedAt) })
	return code, reviewers
}

func assertNativeQltyScanOrder(t *testing.T, project model.Project, task model.ExecutionPlan, code []model.Attempt, reviewer model.Attempt, tree string) {
	t.Helper()
	root, err := externalQualityRoot(project, project.Policy.Quality)
	requireWorkflowSuccess(t, err)
	jobs := filepath.Join(root, "jobs")
	entries, err := os.ReadDir(jobs)
	requireWorkflowSuccess(t, err)
	var scans []verification.JobResult
	for _, entry := range entries {
		reportPath := filepath.Join(jobs, entry.Name(), "report.json")
		raw, err := os.ReadFile(reportPath)
		if os.IsNotExist(err) {
			continue
		}
		requireWorkflowSuccess(t, err)
		var report verification.JobReport
		requireWorkflowSuccess(t, json.Unmarshal(raw, &report))
		if report.PlanID == task.ID && len(report.Results) == 1 && report.Results[0].Name == "coding-qlty" && report.CandidateCommit != task.Base {
			scans = append(scans, report.Results[0])
		}
	}
	slices.SortFunc(scans, func(a, b verification.JobResult) int { return compareQltySchedulerTime(t, a.StartedAt, b.StartedAt) })
	if len(scans) != 2*len(code)+1 {
		t.Fatalf("expected one pre/post scan per Coding invocation plus the integrated scan, got %d: %v", len(scans), scans)
	}
	for i, attempt := range code {
		before, after := scans[2*i], scans[2*i+1]
		if compareQltySchedulerTime(t, before.FinishedAt, attempt.StartedAt) > 0 || compareQltySchedulerTime(t, after.StartedAt, attempt.FinishedAt) < 0 {
			t.Fatalf("host scans did not bracket Coding attempt %s", attempt.AttemptID)
		}
	}
	integrated := scans[len(scans)-1]
	if integrated.CandidateTree != tree || compareQltySchedulerTime(t, integrated.FinishedAt, reviewer.StartedAt) > 0 {
		t.Fatalf("Reviewer started without a completed host scan of the integrated tree %s", tree)
	}
	t.Logf("Reviewer attempt %s verified integrated tree %s after %d Coding invocation(s)", reviewer.AttemptID, tree, len(code))
}

func compareQltySchedulerTime(t *testing.T, a, b string) int {
	t.Helper()
	start, err := time.Parse(time.RFC3339Nano, a)
	requireWorkflowSuccess(t, err)
	end, err := time.Parse(time.RFC3339Nano, b)
	requireWorkflowSuccess(t, err)
	return start.Compare(end)
}
