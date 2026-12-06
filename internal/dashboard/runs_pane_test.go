package dashboard

import (
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"whirlwind/internal/control"
	"whirlwind/internal/model"
)

const (
	runsFixtureReviewModel = "review-model"
)

func runList(d *Dashboard) *tview.List {
	d.focus = 2
	return d.focusedPanel().(*tview.List)
}

func TestRunsReplacePlansAndShowNewestAgentHistory(t *testing.T) {
	d := New()
	screen := tcell.NewSimulationScreen("UTF-8")
	d.SetScreen(screen)
	t.Cleanup(screen.Fini)
	screen.SetSize(180, 60)
	d.Present(control.Snapshot{
		"projects":        {record("p", model.Project{ID: "p", Name: "Repo"}), record("other", model.Project{ID: "other", Name: "Other Repo"})},
		"execution_plans": {record("t", model.ExecutionPlan{ID: "t", ProjectID: "p"})},
		"operations": {
			record("successful-ideation", model.Operation{Kind: "ideation", Subject: "p", Stage: "complete", StartedAt: "2026-11-10T10:00:00Z"}),
			record("no-ideas", model.Operation{Kind: "ideation", Subject: "other", Stage: "failed", FailureKind: model.IdeationNoQualifyingDirection, StartedAt: "2026-11-08T09:00:00Z"}),
		},
		"sessions": {
			record("old", model.Attempt{AttemptID: "old", ProjectID: "p", Role: "code", Provider: "codex", Model: "old-model", Status: "complete", Finished: true, StartedAt: "2026-11-08T09:00:00Z"}),
			record("latest", model.Attempt{AttemptID: "latest", ProjectID: "p", Role: "ideate", Provider: "cursor", ResolvedModel: "live-model", EffectiveThinking: &model.ThinkingChoice{Value: "high"}, Status: "running", StartedAt: "2026-11-08T12:00:00+02:00"}),
			record("failed", model.Attempt{AttemptID: "failed", Task: "t", Role: "review", Provider: "claude", Model: runsFixtureReviewModel, Thinking: &model.ThinkingChoice{Value: "low"}, Status: "failed", StartedAt: "2026-11-08T09:30:00Z", Error: "provider disconnected"}),
			record("other", model.Attempt{AttemptID: "other", ProjectID: "other", Role: "plan", Provider: "hidden", Status: "running", StartedAt: "2026-11-09T10:00:00Z"}),
			record("queued", model.Attempt{Status: "queued"}),
			record("cancelled", model.Attempt{Status: "cancelled"}),
			record("interrupted", model.Attempt{Role: "code", Status: "interrupted", StartedAt: "2026-11-08T09:00:00Z"}),
		},
	})
	d.ForceDraw()
	view := screenText(screen)
	if !strings.Contains(view, " Runs ") || strings.Contains(view, " Plans ") {
		t.Fatalf("Runs did not replace Plans: %s", view)
	}
	list := runList(d)
	if list.GetItemCount() != 4 {
		t.Fatalf("want four runs across both projects after hiding successes, got %d", list.GetItemCount())
	}
	if first, _ := list.GetItemText(0); !strings.Contains(first, "Other Repo") || !strings.Contains(first, "plan") {
		t.Errorf("newest run from the other project missing: %s", first)
	}
	assertNewestRunRows(t, list)
	d.projects.SetCurrentItem(1)
	if list.GetItemCount() != 4 || list.GetCurrentItem() != 0 {
		t.Fatal("selecting a project changed the global Runs list")
	}
	first, second := list.GetItemText(1)
	if !strings.Contains(first, "running") || !strings.Contains(second, "high") {
		t.Fatalf("missing effective run state: %s %s", first, second)
	}
	list.SetCurrentItem(2)
	for _, want := range []string{runsFixtureReviewModel, "low", "failed", "provider disconnected", "2026-11-08T09:30:00Z"} {
		if !strings.Contains(d.detail.GetText(false), want) {
			t.Errorf("selected run detail missing %q", want)
		}
	}
	last, _ := list.GetItemText(3)
	if !strings.Contains(last, "interrupted") || strings.Contains(view, "No qualifying ideas") || strings.Contains(view, "old-model") || strings.Contains(view, "successful-ideation") {
		t.Fatalf("want interrupted runs visible and non-error outcomes hidden: %s\n%s", last, view)
	}
}

func assertNewestRunRows(t *testing.T, list *tview.List) {
	t.Helper()
	for i, want := range []string{"ideate", "review"} {
		primary, secondary := list.GetItemText(i + 1)
		if !strings.Contains(primary, want) {
			t.Errorf("row %d: %q", i, primary)
		}
		for _, field := range []string{[]string{"live-model", runsFixtureReviewModel}[i], "2026-11-08"} {
			if !strings.Contains(secondary, field) {
				t.Errorf("run row missing %q: %s", field, secondary)
			}
		}
	}
}

func TestRunSelectionSurvivesRefreshAndNewerRuns(t *testing.T) {
	d := New()
	snapshot := control.Snapshot{
		"projects": {record("p", model.Project{ID: "p", Name: "Repo"})},
		"sessions": {record("old", model.Attempt{AttemptID: "old", ProjectID: "p", Role: "code", Status: "in_process", StartedAt: "2026-11-08T09:00:00Z"}), record("new", model.Attempt{AttemptID: "new", ProjectID: "p", Role: "review", Status: "running", StartedAt: "2026-11-08T10:00:00Z"})},
	}
	d.Present(snapshot)
	list := runList(d)
	list.SetCurrentItem(1)
	snapshot["sessions"] = append(snapshot["sessions"], record("newest", model.Attempt{AttemptID: "newest", ProjectID: "p", Role: "plan", Status: "running", StartedAt: "2026-11-08T11:00:00Z"}))
	d.Present(snapshot)
	primary, _ := list.GetItemText(list.GetCurrentItem())
	if !strings.Contains(primary, "code") {
		t.Fatalf("refresh changed selected run: %q", primary)
	}
}

func TestProjectsHaveNoWhiteSelectionBackground(t *testing.T) {
	d := New()
	screen := tcell.NewSimulationScreen("UTF-8")
	d.SetScreen(screen)
	t.Cleanup(screen.Fini)
	screen.SetSize(120, 35)
	d.Present(control.Snapshot{"projects": {record("p", model.Project{ID: "p", Name: "ProjectWithoutHighlight"})}})
	d.ForceDraw()
	cells, _, _ := screen.GetContents()
	for i := 0; i+len("ProjectWithoutHighlight") <= len(cells); i++ {
		var text strings.Builder
		for j := range len("ProjectWithoutHighlight") {
			text.WriteString(string(cells[i+j].Runes))
		}
		if text.String() == "ProjectWithoutHighlight" {
			_, background, _ := cells[i].Style.Decompose()
			if background == tcell.ColorWhite {
				t.Fatal("project selection still has white background")
			}
			return
		}
	}
	t.Fatal("project row not rendered")
}

func TestProjectRunWithoutTaskCannotActOnUnrelatedTask(t *testing.T) {
	d := New()
	d.Present(control.Snapshot{
		"projects":        {record("p", model.Project{ID: "p", Name: "Repo"})},
		"execution_plans": {record("t", model.ExecutionPlan{ID: "t", ProjectID: "p"})},
		"sessions":        {record("ideate", model.Attempt{AttemptID: "ideate", ProjectID: "p", Role: "ideate", Status: "running"})},
	})
	if _, _, ok := d.selectedPlanRecord(); ok {
		t.Fatal("project-level run selected unrelated task for decisions")
	}
	d.focus = 3
	d.input(tcell.NewEventKey(tcell.KeyRune, 't', tcell.ModNone))
	if d.modal == nil {
		t.Fatal("Inbox task chooser unavailable")
	}
}

func TestInboxTaskInspectionRemainsSelectedAcrossRunRefresh(t *testing.T) {
	d := New()
	snapshot := control.Snapshot{
		"projects":        {record("p", model.Project{ID: "p", Name: "Repo"})},
		"execution_plans": {record("first", model.ExecutionPlan{ID: "first", ProjectID: "p"}), record("second", model.ExecutionPlan{ID: "second", ProjectID: "p"})},
		"sessions":        {record("run", model.Attempt{AttemptID: "run", ProjectID: "p", Task: "first", Role: "code"})},
	}
	d.Present(snapshot)
	d.focus = 3
	d.input(tcell.NewEventKey(tcell.KeyRune, 't', tcell.ModNone))
	chooser := d.modal.(*tview.List)
	chooser.SetCurrentItem(1)
	chooser.InputHandler()(tcell.NewEventKey(tcell.KeyEnter, 0, tcell.ModNone), func(tview.Primitive) {
		// This fixture drives list selection without a tview focus dispatcher.
	})
	d.Present(snapshot)
	task, _, ok := d.selectedPlanRecord()
	if !ok || task.ID != "second" {
		t.Fatalf("refresh switched Inbox task: %+v", task)
	}
}

func TestUnreadableRunsClearStaleHistory(t *testing.T) {
	d := New()
	d.Present(control.Snapshot{"sessions": {record("old", model.Attempt{AttemptID: "old", Role: "code"})}})
	d.Present(control.Snapshot{"sessions": {{ID: "broken", Data: []byte("{")}}})
	primary, _ := runList(d).GetItemText(0)
	if !strings.Contains(primary, "Cannot read run history") {
		t.Fatalf("missing read failure: %q", primary)
	}
	if len(d.runRows) != 0 || d.runID != "" {
		t.Fatal("unreadable history retained stale selection")
	}
}

func TestPlannerRunStatusReportsPublicationRatherThanProviderExit(t *testing.T) {
	d := New(t.TempDir())
	attempt := model.Attempt{AttemptID: "plan-run", Provider: "fixture", Role: "plan", Finished: true, Status: model.AttemptAwaitingPlanPublication}
	present := func() (row string, details string) {
		d.Present(control.Snapshot{"sessions": {record(attempt.AttemptID, attempt)}})
		row, _ = runList(d).GetItemText(0)
		return row, d.detail.GetText(false)
	}
	row, details := present()
	if !strings.Contains(row, "awaiting plan publication") || !strings.Contains(details, "Status: awaiting plan publication") {
		t.Fatalf("pending publication not visible: %q\n%s", row, details)
	}
	attempt.Status = "failed"
	attempt.Error = "Planner did not write the assigned plan.md; retry planning"
	row, details = present()
	if !strings.Contains(row, "failed") || !strings.Contains(details, attempt.Error) {
		t.Fatalf("publication failure not visible: %q\n%s", row, details)
	}
	attempt.Status, attempt.Error = "complete", ""
	row, _ = present()
	if row != "No runs" {
		t.Fatalf("successful publication should disappear from Runs: %q", row)
	}
}
