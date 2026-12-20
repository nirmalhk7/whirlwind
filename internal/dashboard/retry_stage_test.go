package dashboard

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"whirlwind/internal/control"
	"whirlwind/internal/model"
)

func TestFailedTaskDetailsRetrySendsSelectedPlanVersion(t *testing.T) {
	d := New(t.TempDir())
	screen := dashboardScreen(t, d)
	plan := model.ExecutionPlan{
		ID: "retry-task", ProjectID: "p", PlanVersion: 3, Stage: "paused", ResumeStage: "coding", Error: "Provider unavailable",
		Selection: &model.SelectionAuthorization{CandidateID: "idea", SelectedAt: "now"},
		Plan:      &model.PlanSpecification{Objective: "Keep this plan"}, PlanDocument: &model.PlanDocument{ApprovedHash: "approved"},
	}
	row := record(plan.ID, plan)
	row.Version = 12
	d.Present(control.Snapshot{
		"projects":        {record("p", model.Project{ID: "p"})},
		"execution_plans": {row},
	})
	requests := make(chan control.Request, 1)
	d.SetCommandHandler(func(_ context.Context, req control.Request) (json.RawMessage, error) {
		requests <- req
		return nil, nil
	})
	d.openTaskDetails(0)
	d.ForceDraw()
	if !strings.Contains(screenText(screen), "Press r to retry the failed stage") {
		t.Fatal("task details did not show the retry control")
	}
	d.input(tcell.NewEventKey(tcell.KeyRune, 'r', tcell.ModNone))
	modal, ok := d.modal.(*tview.Modal)
	if !ok {
		t.Fatalf("retry key opened %T, want confirmation", d.modal)
	}
	select {
	case req := <-requests:
		t.Fatalf("opening retry confirmation submitted %+v", req)
	default:
	}
	modal.InputHandler()(tcell.NewEventKey(tcell.KeyEnter, 0, tcell.ModNone), func(p tview.Primitive) { d.SetFocus(p) })
	req := receivePlanReviewRequest(t, requests)
	if req.Operation != control.PlanRetryOperation || req.ProjectID != plan.ProjectID || req.PlanID != plan.ID ||
		req.ExpectedVersion != row.Version || req.IdempotencyKey == "" {
		t.Fatalf("wrong retry command: %+v", req)
	}
}

func TestRetryConfirmationCannotSubmitAfterSnapshotBecomesReadOnly(t *testing.T) {
	d := New(t.TempDir())
	screen := dashboardScreen(t, d)
	plan := model.ExecutionPlan{
		ID: "retry-task", ProjectID: "p", PlanVersion: 3, Stage: "paused", ResumeStage: "coding", Error: "Provider unavailable",
		Selection: &model.SelectionAuthorization{CandidateID: "idea", SelectedAt: "now"},
		Plan:      &model.PlanSpecification{Objective: "Keep this plan"}, PlanDocument: &model.PlanDocument{ApprovedHash: "approved"},
	}
	row := record(plan.ID, plan)
	row.Version = 12
	snapshot := control.Snapshot{
		"projects":        {record("p", model.Project{ID: "p"})},
		"execution_plans": {row},
		"supervisor":      {record("local", map[string]bool{"online": true})},
	}
	d.Present(snapshot)
	requests := make(chan control.Request, 4)
	d.SetCommandHandler(func(_ context.Context, req control.Request) (json.RawMessage, error) {
		if req.Operation == control.TaskRecoveryOperation {
			return json.RawMessage(`{}`), nil
		}
		requests <- req
		return nil, nil
	})
	d.openTaskDetails(0)
	d.ForceDraw()
	if !strings.Contains(screenText(screen), "Press r to retry the failed stage") {
		t.Fatal("task details did not show the retry control")
	}
	d.input(tcell.NewEventKey(tcell.KeyRune, 'r', tcell.ModNone))
	modal, ok := d.modal.(*tview.Modal)
	if !ok {
		t.Fatalf("retry key opened %T, want confirmation", d.modal)
	}
	select {
	case req := <-requests:
		t.Fatalf("opening retry confirmation submitted %+v", req)
	default:
	}
	snapshot["supervisor"] = []model.Record{record("local", map[string]bool{"online": false})}
	d.Present(snapshot)
	modal.InputHandler()(tcell.NewEventKey(tcell.KeyEnter, 0, tcell.ModNone), func(p tview.Primitive) { d.SetFocus(p) })
	if !strings.Contains(d.status.GetText(false), "read-only") {
		t.Fatalf("confirmation was not rejected as read-only: %q", d.status.GetText(false))
	}
	select {
	case req := <-requests:
		t.Fatalf("read-only confirmation dispatched %+v", req)
	default:
	}
}
