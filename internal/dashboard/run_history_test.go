package dashboard

import (
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"whirlwind/internal/control"
	"whirlwind/internal/model"
)

func TestRunHistoryShowsAllSavedOutcomesAndKeepsNavigation(t *testing.T) {
	d := New()
	screen := dashboardScreen(t, d)
	snapshot := control.Snapshot{
		"sessions": {
			record("failed", model.Attempt{Role: "review", Status: "failed", StartedAt: "2026-11-08T10:00:00Z"}),
			record("finished", model.Attempt{Role: "code", Status: "complete", StartedAt: "2026-11-08T09:00:00Z"}),
			record("cancelled", model.Attempt{Role: "finalizer", Status: "cancelled", StartedAt: "2026-11-08T08:00:00Z"}),
			record("legacy", model.Attempt{Role: "submit", Status: "expired", StartedAt: "2026-11-08T04:00:00Z"}),
		},
		"operations": {
			record("completed-ideation", model.Operation{Kind: "ideation", Stage: "complete", StartedAt: "2026-11-08T07:00:00Z"}),
			record("empty-ideation", model.Operation{Kind: "ideation", Stage: "complete", FailureKind: model.IdeationNoQualifyingDirection, StartedAt: "2026-11-08T06:00:00Z"}),
			record("completed-setup", model.Operation{Kind: "project_setup", Stage: "complete", StartedAt: "2026-11-08T05:00:00Z"}),
		},
	}
	d.Present(snapshot)
	if len(d.runRows) != 1 {
		t.Fatal("compact Runs should still show only active and attention-worthy runs")
	}
	d.SetFocus(d.inbox)
	d.taskView = true
	d.planID = "selected-plan"
	d.detail.SetText("selected plan details")
	d.input(tcell.NewEventKey(tcell.KeyRune, 'R', tcell.ModShift))
	d.ForceDraw()
	view := screenText(screen)
	for _, want := range []string{"All runs (7)", "completed", "cancelled", "expired", "completed-ideation", "No qualifying ideas", "completed-setup", "Esc back"} {
		if !strings.Contains(view, want) {
			t.Fatalf("expanded runs omitted %q:\n%s", want, view)
		}
	}
	if strings.Contains(view, "Projects") || len(d.runRows) != 7 {
		t.Fatalf("history did not fill the screen:\n%s", view)
	}
	x, y, _, _ := d.runs.GetInnerRect()
	for _, step := range []struct {
		action tview.MouseAction
		index  int
	}{
		{tview.MouseScrollDown, 1},
		{tview.MouseScrollUp, 0},
	} {
		event := tcell.NewEventMouse(x+2, y+1, tcell.ButtonNone, tcell.ModNone)
		if remaining, _ := d.captureDashboardMouse(event, step.action); remaining != nil || d.runs.GetCurrentItem() != step.index {
			t.Fatalf("history wheel action %v did not select row %d", step.action, step.index)
		}
	}
	d.runs.SetCurrentItem(3)
	snapshot["sessions"] = append(snapshot["sessions"], record("newer", model.Attempt{Role: "plan", Status: "running", StartedAt: "2026-11-08T12:00:00Z"}))
	d.Present(snapshot)
	if current := d.runRows[d.runs.GetCurrentItem()].id; current != "completed-ideation" {
		t.Fatalf("history refresh changed the selected run to %q", current)
	}
	d.taskView = true
	d.planID = "selected-plan"
	d.detail.SetText("selected plan details")
	d.ForceDraw()
	x, y, _, _ = d.runs.GetInnerRect()
	offset, _ := d.runs.GetOffset()
	mouse := tcell.NewEventMouse(x+2, y+2*(d.runs.GetCurrentItem()-offset)+1, tcell.Button1, tcell.ModNone)
	mouse, action := d.captureDashboardMouse(mouse, tview.MouseLeftClick)
	if mouse == nil {
		t.Fatal("expanded history intercepted the row before dispatch")
	}
	d.modal.MouseHandler()(action, mouse, func(p tview.Primitive) { d.SetFocus(p) })
	details, ok := d.modal.(*tview.TextView)
	if !ok || !strings.Contains(details.GetText(false), "ID run: completed-ideation") {
		t.Fatalf("clicking the details line did not show the selected run: %T", d.modal)
	}
	d.input(tcell.NewEventKey(tcell.KeyEscape, 0, tcell.ModNone))
	if d.modal != d.runHistory || d.runRows[d.runs.GetCurrentItem()].id != "completed-ideation" {
		t.Fatal("closing run details did not restore history and selection")
	}
	d.input(tcell.NewEventKey(tcell.KeyEscape, 0, tcell.ModNone))
	if d.modal != nil || d.runHistory != nil || !d.inbox.HasFocus() || d.runRows[d.runs.GetCurrentItem()].id != "failed" || len(d.runRows) != 2 {
		t.Fatal("closing history did not restore focused dashboard and its compact Runs filter")
	}
	if !d.taskView || d.planID != "selected-plan" || d.detail.GetText(false) != "selected plan details" {
		t.Fatal("opening run logs replaced the selected plan")
	}
}
