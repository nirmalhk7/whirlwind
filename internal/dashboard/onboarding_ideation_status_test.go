package dashboard

import (
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"whirlwind/internal/control"
	"whirlwind/internal/model"
)

func TestRegistrationIdeationUsesIdeationRunType(t *testing.T) {
	d := New(t.TempDir())
	screen := dashboardScreen(t, d)
	screen.SetSize(100, 24)
	d.Present(control.Snapshot{
		"projects": {record("p", model.Project{ID: "p", Name: "Project", Status: "error"})},
		"operations": {record("auto", model.Operation{
			Kind: "ideation", Subject: "p", Stage: "failed", Error: "project setup failed; retry setup or start ideation manually",
			Input: map[string]string{"trigger": "project_registration", "project_id": "p", "day": "2026-11-24"},
		})},
	})
	d.ForceDraw()
	if !strings.Contains(screenText(screen), "ID · failed") {
		t.Fatal("registration-triggered run did not use the Ideation type")
	}
	for range 2 {
		d.input(tcell.NewEventKey(tcell.KeyTab, 0, tcell.ModNone))
	}
	d.input(tcell.NewEventKey(tcell.KeyEnter, 0, tcell.ModNone))
	view, ok := d.modal.(*tview.TextView)
	if !ok || !strings.Contains(view.GetText(false), "Trigger: project registration (automatic)") ||
		!strings.Contains(view.GetText(false), "Run error: project setup failed") {
		t.Fatal("Runs detail did not explain the automatic trigger and why no attempt started")
	}
}
