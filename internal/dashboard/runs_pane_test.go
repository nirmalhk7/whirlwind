package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"whirlwind/internal/control"
	"whirlwind/internal/model"
)

const (
	runsFixtureReviewModel = "review-model"
)

func TestRunsShowLocalTimestampBeforeRunID(t *testing.T) {
	d := New()
	d.Present(control.Snapshot{
		"operations": {record("idea-run", model.Operation{Kind: "ideation", Subject: "p", Stage: "failed", StartedAt: "2026-11-08T09:00:00Z"})},
		"sessions":   {record("code-run", model.Attempt{AttemptID: "code-run", Role: "code", Provider: "codex", Status: "running", Model: "live-model", StartedAt: "2026-11-08T10:00:00Z"})},
	})
	for i, expected := range []struct {
		hour int
		id   string
	}{
		{10, "code-run"}, {9, "idea-run"},
	} {
		_, details := d.runs.GetItemText(i)
		want := time.Date(2026, 11, 8, expected.hour, 0, 0, 0, time.UTC).Local().Format("2006-01-02 15:04") + " · " + expected.id
		if !strings.HasPrefix(details, want) {
			t.Errorf("row %d details = %q, want prefix %q", i, details, want)
		}
	}
}

func TestRunsShowQueuedScheduledIdeation(t *testing.T) {
	d := New()
	d.Present(control.Snapshot{
		"operations": {
			record("scheduled", model.Operation{Kind: "ideation", Subject: "p", Stage: "queued", Input: map[string]string{"trigger": "cron"}}),
			record("legacy", model.Operation{Kind: "ideation", Subject: "p", Stage: "queued", Input: map[string]string{"trigger": "project_registration"}}),
		},
	})
	list := runList(d)
	if list.GetItemCount() != 1 {
		t.Fatalf("Runs has %d items, want one scheduled ideation run", list.GetItemCount())
	}
	label, details := list.GetItemText(0)
	if !strings.Contains(label, "ID · queued") || !strings.HasSuffix(details, " · scheduled") {
		t.Fatalf("queued scheduled run row = %q / %q", label, details)
	}
}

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
	if first, _ := list.GetItemText(0); !strings.Contains(first, "Other Repo") || !strings.HasPrefix(first, "PL ·") {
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
	for i, want := range []string{"ID ·", "RE ·"} {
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

func TestRunsRenderWhiteDetailsAndBoldStatusColors(t *testing.T) {
	d := New()
	screen := tcell.NewSimulationScreen("UTF-8")
	d.SetScreen(screen)
	t.Cleanup(screen.Fini)
	screen.SetSize(200, 40)
	d.Present(control.Snapshot{
		"projects": {record("p", model.Project{ID: "p"})},
		"sessions": {record("coding", model.Attempt{
			ProjectID: "p", Role: "code", ProviderName: "Codex", Model: "test-model",
			Status: "running", StartedAt: "2026-11-08T10:00:00Z",
		})},
		"operations": {record("failed-idea", model.Operation{
			Kind: "ideation", Subject: "p", Stage: "failed", StartedAt: "2026-11-08T09:00:00Z",
		})},
	})
	for _, selected := range []int{0, 1} {
		d.runs.SetCurrentItem(selected)
		d.ForceDraw()
		x, y, _, _ := d.runs.GetInnerRect()
		for _, run := range []struct {
			row    int
			prefix string
			status string
			color  tcell.Color
		}{
			{0, "CD · Codex · ", "running", tcell.ColorGreen},
			{1, "ID · ", "failed", tcell.ColorRed},
		} {
			top := y + 2*run.row
			for i, want := range run.status {
				char, _, style, _ := screen.GetContent(x+len([]rune(run.prefix))+i, top)
				foreground, _, attributes := style.Decompose()
				if char != want || foreground != run.color || attributes&tcell.AttrBold == 0 {
					t.Errorf("selection %d: %s cell %d = %q, color %v, attributes %v", selected, run.status, i, char, foreground, attributes)
				}
			}
			_, _, primary, _ := screen.GetContent(x, top)
			_, _, details, _ := screen.GetContent(x, top+1)
			_, primaryBackground, _ := primary.Decompose()
			foreground, background, _ := details.Decompose()
			if foreground != tcell.ColorWhite || background == tcell.ColorWhite || background != primaryBackground {
				t.Errorf("selection %d: %s details need white text and the row's contrasting background, got %v on %v (primary %v)", selected, run.status, foreground, background, primaryBackground)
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
	if !strings.HasPrefix(primary, "CD ·") {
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
		"sessions":        {record("run", model.Attempt{AttemptID: "run", ProjectID: "p", Task: "first", Role: "code", Status: "running"})},
	}
	d.Present(snapshot)
	d.focus = 3
	d.input(tcell.NewEventKey(tcell.KeyRune, 't', tcell.ModNone))
	chooser := d.modal.(*tview.List)
	chooser.SetCurrentItem(1)
	d.Present(snapshot)
	chooser.InputHandler()(tcell.NewEventKey(tcell.KeyEnter, 0, tcell.ModNone), func(tview.Primitive) {
		// This fixture drives list selection without a tview focus dispatcher.
	})
	d.Present(snapshot)
	task, _, ok := d.selectedPlanRecord()
	if !ok || task.ID != "second" {
		t.Fatalf("refresh switched Inbox task: %+v", task)
	}
}

func TestTaskChooserClosesWhenItsPlansDisappear(t *testing.T) {
	d := New()
	snapshot := control.Snapshot{
		"projects":        {record("p", model.Project{ID: "p"})},
		"execution_plans": {record("task", model.ExecutionPlan{ID: "task", ProjectID: "p"})},
	}
	d.Present(snapshot)
	d.SetFocus(d.inbox)
	d.input(tcell.NewEventKey(tcell.KeyRune, 't', tcell.ModNone))
	chooser, ok := d.modal.(*tview.List)
	if !ok {
		t.Fatalf("opening tasks showed %T", d.modal)
	}
	delete(snapshot, "execution_plans")
	d.Present(snapshot)
	chooser.InputHandler()(tcell.NewEventKey(tcell.KeyEnter, 0, tcell.ModNone), func(tview.Primitive) {})
	if d.modal != nil || !strings.Contains(d.status.GetText(false), "task no longer available") {
		t.Fatalf("selecting a removed task left %T and status %q", d.modal, d.status.GetText(false))
	}
}

func TestTaskChooserKeepsTheExplicitSelectionUntilAnotherTaskIsChosen(t *testing.T) {
	for _, name := range []string{"cancel", "cancel after reorder", "cancel after removal", "confirm new task"} {
		t.Run(name, func(t *testing.T) {
			d := New(t.TempDir())
			alpha := record("alpha", model.ExecutionPlan{ID: "alpha", ProjectID: "p"})
			beta := record("beta", model.ExecutionPlan{ID: "beta", ProjectID: "p"})
			snapshot := control.Snapshot{
				"projects":        {record("p", model.Project{ID: "p"})},
				"execution_plans": {alpha, beta},
			}
			d.Present(snapshot)
			d.SetFocus(d.inbox)
			// Alpha is the plan explicitly chosen before reopening the chooser.
			d.taskView = true
			d.input(tcell.NewEventKey(tcell.KeyRune, 't', tcell.ModNone))
			chooser, ok := d.modal.(*tview.List)
			if !ok {
				t.Fatalf("opening tasks showed %T", d.modal)
			}
			chooser.SetCurrentItem(1)
			switch name {
			case "cancel after reorder":
				snapshot["execution_plans"] = []model.Record{beta, alpha}
				d.Present(snapshot)
			case "cancel after removal":
				snapshot["execution_plans"] = []model.Record{beta}
				d.Present(snapshot)
			}
			if index := chooser.GetCurrentItem(); d.planRows[index].ID != "beta" {
				t.Fatalf("chooser highlight moved to %q", d.planRows[index].ID)
			}
			if name == "confirm new task" {
				chooser.InputHandler()(tcell.NewEventKey(tcell.KeyEnter, 0, tcell.ModNone), func(tview.Primitive) {})
				if !d.taskView || d.planID != "beta" {
					t.Fatalf("confirmed task %q did not replace the prior selection", d.planID)
				}
				return
			}
			d.input(tcell.NewEventKey(tcell.KeyEscape, 0, tcell.ModNone))
			if name == "cancel after removal" {
				if d.taskView {
					t.Fatalf("cancel silently made %q the explicit selection", d.planID)
				}
				return
			}
			if !d.taskView || d.planID != "alpha" || d.planRows[d.plans.GetCurrentItem()].ID != "alpha" {
				t.Fatalf("cancel did not restore the previous selection: %q", d.planID)
			}
		})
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

func TestRunsShowsOnlySupportedRunTypes(t *testing.T) {
	d := New()
	known := map[string]string{"ideate": "ID", "plan": "PL", "code": "CD", "review": "RE", "finalizer": "FZ"}
	var sessions []model.Record
	for role := range known {
		sessions = append(sessions, record(role, model.Attempt{Role: role, Status: "failed"}))
	}
	sessions = append(sessions, record("other", model.Attempt{Role: "other", Status: "failed"}))
	d.Present(control.Snapshot{"sessions": sessions})
	for index, row := range d.runRows {
		label, _ := d.runs.GetItemText(index)
		want, ok := known[row.id]
		if !ok || !strings.HasPrefix(label, want+" ·") {
			t.Fatalf("unexpected run type for %q: %q", row.id, label)
		}
		delete(known, row.id)
	}
	if len(known) != 0 {
		t.Fatalf("Runs omitted types: %v", known)
	}
}

func TestSuccessfulEmptyIdeationDetails(t *testing.T) {
	run := ideationRunView{Operation: model.Operation{Kind: "ideation", Stage: "complete"}}
	details := ideationRunDetails("empty", run)
	if !strings.Contains(details, "Ideas saved: 0 of 4") || strings.Contains(details, "Run error") {
		t.Fatal(details)
	}
}
