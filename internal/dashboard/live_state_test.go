package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"whirlwind/internal/control"
	"whirlwind/internal/model"
)

func TestDashboardRefreshErrorDistinguishesMissingAndStaleState(t *testing.T) {
	for _, saved := range []bool{false, true} {
		d := New()
		screen := dashboardScreen(t, d)
		screen.SetSize(60, 20)
		if saved {
			d.Present(control.Snapshot{
				"projects": {record("p", model.Project{ID: "p", Name: "Last saved project"})},
			})
		}
		d.stateReadError = errors.New("fixture read failed")
		d.showStateReadError()
		d.ForceDraw()
		badge, summary := "[ERROR ]", "No local state has loaded"
		if saved {
			badge, summary = "[STALE ]", "Showing the last successful view"
		}
		if view := screenText(screen); !strings.Contains(view, badge) || !strings.Contains(view, "! details") {
			t.Fatalf("saved=%t: missing refresh state or shortcut:\n%s", saved, view)
		}
		d.input(tcell.NewEventKey(tcell.KeyRune, '!', tcell.ModNone))
		view, ok := d.modal.(*tview.TextView)
		if !ok || !strings.Contains(view.GetText(false), summary) || !strings.Contains(view.GetText(false), "fixture read failed") {
			t.Fatalf("saved=%t: refresh failure details unavailable", saved)
		}
		d.input(tcell.NewEventKey(tcell.KeyEscape, 0, tcell.ModNone))
		if d.modal != nil || !d.projects.HasFocus() {
			t.Fatalf("saved=%t: closing refresh failure lost dashboard focus", saved)
		}
	}
}

func TestDashboardStatusKeepsActionFeedbackAcrossUnchangedRefresh(t *testing.T) {
	status := &dashboardStatus{TextView: tview.NewTextView()}
	status.showState("Connected")
	status.SetText("Decision saved")
	status.showState("Connected")
	if text := status.GetText(false); text != "Decision saved" {
		t.Fatalf("unchanged refresh hid the decision result: %q", text)
	}
	status.showState("Read-only")
	if text := status.GetText(false); text != "Read-only" {
		t.Fatalf("feedback hid changed supervisor state: %q", text)
	}
	status.SetText("Returned from run logs")
	status.actionAt = time.Now().Add(-10 * time.Second)
	status.showState("Read-only")
	if text := status.GetText(false); text != "Read-only" {
		t.Fatalf("feedback did not clear after timeout: %q", text)
	}
}

func TestDashboardRejectsDecisionsWhileKnownReadOnly(t *testing.T) {
	d := New()
	calls := make(chan struct{}, 1)
	d.SetCommandHandler(func(context.Context, control.Request) (json.RawMessage, error) {
		calls <- struct{}{}
		return nil, nil
	})
	d.Present(control.Snapshot{"supervisor": {record("local", map[string]bool{"online": false})}})
	d.submit(control.Request{Operation: "runners.stop"})
	if !strings.Contains(d.status.GetText(false), "read-only") {
		t.Fatalf("no read-only guard: %q", d.status.GetText(false))
	}
	if len(calls) != 0 {
		t.Fatal("read-only view tried to send a mutation")
	}
}

func TestOpenTaskDoesNotSwitchToAnotherPlanWhenItsRecordDisappears(t *testing.T) {
	d := New()
	projects := []model.Record{record("p", model.Project{ID: "p", Name: "fixture"})}
	plan := func(id string) model.Record {
		return record(id, model.ExecutionPlan{ID: id, ProjectID: "p", Stage: "review"})
	}
	d.Present(control.Snapshot{"projects": projects, "execution_plans": {plan("original"), plan("another")}})
	d.taskView, d.modal = true, d.detail
	d.Present(control.Snapshot{"projects": projects, "execution_plans": {plan("another")}})
	if !strings.Contains(d.detail.GetText(false), "no longer in the saved project state") {
		t.Fatalf("open task silently changed identity: %s", d.detail.GetText(false))
	}
	if _, _, ok := d.selectedPlanRecord(); ok {
		t.Fatal("a disappeared task exposed an action on an unrelated plan")
	}
}
