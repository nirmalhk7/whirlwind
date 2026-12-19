package dashboard

import (
	"strings"
	"testing"

	"whirlwind/internal/control"
	"whirlwind/internal/model"
)

func TestTaskDetailsPutsFailingTestSummaryBeforeFullCodingHookError(t *testing.T) {
	fullError := "agent lifecycle hook blocked completion: sandbox post_coding hook failed: checks (npm test) in /worktree: exit status 1\n" +
		"\x1b[31mFAIL\x1b[0m src/__tests__/seoPages.test.ts (7.364 s)\n" +
		"  ● page SEO contracts › gives every shared route its own branded preview and route-specific copy\n" +
		"    TypeError: Cannot read properties of undefined (reading 'title')\n" +
		strings.Repeat("additional diagnostic output\n", 40)
	d := New()
	d.Present(control.Snapshot{
		"execution_plans": {record("plan", model.ExecutionPlan{ID: "plan", Stage: "coding", Error: fullError})},
	})

	view := d.detail.GetText(false)
	wantSummary := "Failing test: FAIL src/__tests__/seoPages.test.ts (7.364 s) — page SEO contracts › gives every shared route its own branded preview and route-specific copy — TypeError: Cannot read properties of undefined (reading 'title')"
	if !strings.Contains(view, wantSummary) {
		t.Fatalf("task details omitted actionable failing test summary %q: %s", wantSummary, view)
	}
	if strings.Index(view, wantSummary) > strings.Index(view, fullError) {
		t.Fatalf("failing test summary was not shown before the full hook error: %s", view)
	}
	if !strings.Contains(view, fullError) {
		t.Fatal("task details omitted the full coding hook error")
	}
}

func TestFailingTestSummaryIncludesTimeoutDetails(t *testing.T) {
	message := "sandbox pre_coding hook failed: checks (npm test) failed\n" +
		"\x1b[31mFAIL\x1b[0m tests/worker.test.ts\n" +
		"  ● waits for the worker\n" +
		"    Exceeded timeout of 5000 ms for a test."

	want := "FAIL tests/worker.test.ts — waits for the worker — Exceeded timeout of 5000 ms for a test."
	if got := failingTestSummary(message); got != want {
		t.Fatalf("failing test summary = %q, want %q", got, want)
	}
}
