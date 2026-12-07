package dashboard

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"whirlwind/internal/control"
	"whirlwind/internal/model"
)

func TestProjectSetupFailureShowsDurableProgressAndOffersExplicitRetry(t *testing.T) {
	d := New()
	d.Present(control.Snapshot{
		"projects": {record("p", model.Project{ID: "p", Name: "Repository", Status: "error"})},
		"operations": {record("setup-1", map[string]any{
			"kind": "project_setup", "subject": "p", "stage": "failed", "error": "Qlty could not install Gitleaks; check approved network access and retry",
			"started_at": time.Now().UTC().Format(time.RFC3339Nano),
			"input": map[string]any{"progress": map[string]any{
				"current": "gitleaks", "completed": []map[string]string{{"name": "qlty catalog", "status": "pass"}},
			}},
		})},
	})
	if len(d.runRows) != 0 {
		t.Fatalf("project setup operation appeared in Runs: %+v", d.runRows)
	}
	d.SetFocus(d.projects)
	d.input(tcell.NewEventKey(tcell.KeyEnter, 0, tcell.ModNone))
	view, ok := d.modal.(*tview.TextView)
	if !ok {
		t.Fatal("Enter on Projects did not open project setup")
	}
	for _, want := range []string{"Project setup", "failed", "qlty catalog", "pass", "gitleaks", "retry"} {
		if !strings.Contains(strings.ToLower(view.GetText(false)), strings.ToLower(want)) {
			t.Fatalf("setup progress detail missing %q: %s", want, view.GetText(false))
		}
	}
	d.input(tcell.NewEventKey(tcell.KeyEscape, 0, tcell.ModNone))
	requests := make(chan control.Request, 1)
	d.SetCommandHandler(func(_ context.Context, request control.Request) (json.RawMessage, error) {
		requests <- request
		return nil, nil
	})
	d.input(tcell.NewEventKey(tcell.KeyRune, 'r', tcell.ModNone))
	select {
	case request := <-requests:
		if request.Operation != "project.setup.retry" || request.ProjectID != "p" || request.ExpectedVersion != 1 || request.IdempotencyKey == "" {
			t.Fatalf("setup retry was not scoped and versioned: %+v", request)
		}
	case <-time.After(time.Second):
		t.Fatal("failed setup did not submit explicit retry command")
	}
}

func TestProjectSetupHistoryNamesDurablePreparationPhases(t *testing.T) {
	for _, test := range []struct {
		name  string
		input map[string]any
		want  string
	}{
		{"prepare", map[string]any{"onboarding": true}, "Preparing quality config"},
		{"catalog", map[string]any{"onboarding": true, "phase": "catalog"}, "Recording scanner configuration"},
		{"qualify", map[string]any{"onboarding": true, "phase": "qualify"}, "Checking project"},
		{"manual", map[string]any{}, "Checking project"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := projectSetupPhaseLabel(test.input); got != test.want {
				t.Fatalf("setup phase label = %q, want %q", got, test.want)
			}
			run := ideationRunView{Operation: model.Operation{Kind: "project_setup", Subject: "p", Stage: "queued", Input: test.input}}
			if details := projectSetupRunDetails("setup", run); !strings.Contains(details, "Phase: "+test.want) {
				t.Fatalf("durable setup details omitted phase %q: %s", test.want, details)
			}
		})
	}
}

func TestCompletedProjectSetupOffersExplicitRecheck(t *testing.T) {
	d := New()
	d.Present(control.Snapshot{
		"projects":   {record("p", model.Project{ID: "p", Name: "Repository", Status: "approved"})},
		"operations": {record("setup-3", map[string]any{"kind": "project_setup", "subject": "p", "stage": "complete", "input": map[string]any{"onboarding": true, "phase": "qualify"}})},
	})
	if row, _ := d.runs.GetItemText(0); row != "No runs" {
		t.Fatalf("completed setup still appears in Runs: %q", row)
	}
	requests := make(chan control.Request, 1)
	d.SetCommandHandler(func(_ context.Context, request control.Request) (json.RawMessage, error) {
		requests <- request
		return nil, nil
	})
	d.focus = 0
	d.input(tcell.NewEventKey(tcell.KeyRune, 'r', tcell.ModNone))
	select {
	case request := <-requests:
		if request.Operation != "project.setup.retry" || request.ProjectID != "p" || request.ExpectedVersion != 1 {
			t.Fatalf("completed setup recheck request is incorrect: %+v", request)
		}
	case <-time.After(time.Second):
		t.Fatal("completed setup did not submit explicit recheck")
	}
}
