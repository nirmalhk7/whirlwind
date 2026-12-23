package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"

	"whirlwind/internal/control"
	"whirlwind/internal/model"
)

func TestFinalizationInspectionDisplaysFullSupervisorFailure(t *testing.T) {
	for _, test := range []struct{ name, reason string }{
		{"missing record", "saved verification \"fixture-verification\" is missing; run approved verification before finalization"},
		{"stale record", "verification evidence does not match the reviewed candidate"},
		{"changed recovery manifest", "local verification setup or recovery requires attention\nunfinished verification manifest changed; inspect original journal before starting another job"},
	} {
		t.Run(test.name, func(t *testing.T) {
			d := New()
			screen := tcell.NewSimulationScreen("UTF-8")
			d.SetScreen(screen)
			screen.SetSize(80, 24)
			plan := model.ExecutionPlan{ID: dashboardPlanOne, ProjectID: dashboardProjectOne, Stage: "approval", Risk: "critical"}
			d.Present(control.Snapshot{
				"projects":        {record(dashboardProjectOne, model.Project{ID: dashboardProjectOne, Name: "Repo"})},
				"execution_plans": {record(dashboardPlanOne, plan)},
			})
			requests := make(chan control.Request, 1)
			d.SetCommandHandler(func(_ context.Context, request control.Request) (json.RawMessage, error) {
				requests <- request
				return nil, errors.New(test.reason)
			})
			d.finalizationView()
			finished := make(chan error, 1)
			go func() { finished <- d.Run() }()
			t.Cleanup(func() {
				d.Stop()
				select {
				case err := <-finished:
					if err != nil {
						t.Error(err)
					}
				case <-time.After(time.Second):
					t.Error("dashboard did not stop")
				}
			})

			request := receivePlanReviewRequest(t, requests)
			if request.Operation != "finalization.inspect" || request.PlanID != plan.ID || request.ExpectedVersion != 1 {
				t.Fatalf("unexpected finalization inspection request: %+v", request)
			}
			want := strings.Join(strings.Fields(test.reason), " ")
			deadline := time.Now().Add(time.Second)
			for {
				screenText := strings.ReplaceAll(readDashboardScreenText(d, screen), "║", " ")
				rendered := strings.Join(strings.Fields(screenText), " ")
				if strings.Contains(rendered, want) {
					if strings.Contains(rendered, "Approve local finalization") {
						t.Fatal("failed inspection exposed approval")
					}
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("finalization error was clipped or hidden: %s", rendered)
				}
				time.Sleep(10 * time.Millisecond)
			}
		})
	}
}

func TestCompletedFinalizationInspectionDisplaysReadOnlyReport(t *testing.T) {
	d := New()
	screen := tcell.NewSimulationScreen("UTF-8")
	d.SetScreen(screen)
	screen.SetSize(140, 32)
	plan := model.ExecutionPlan{
		ID: dashboardPlanOne, ProjectID: dashboardProjectOne, Stage: "complete",
		Issue: model.Issue{Title: "Delivered plan"}, Delivery: &model.LocalDelivery{Stage: "complete"},
	}
	other := model.ExecutionPlan{
		ID: "other-plan", ProjectID: dashboardProjectOne, Stage: "coding",
		IdeaID: "other-idea", Issue: model.Issue{Title: "Other plan"},
	}
	savedPlan, savedOther := record(plan.ID, plan), record(other.ID, other)
	snapshot := control.Snapshot{
		"projects":        {record(dashboardProjectOne, model.Project{ID: dashboardProjectOne, Name: "Fixture repository"})},
		"execution_plans": {savedPlan, savedOther},
	}
	d.Present(snapshot)
	d.SetFocus(d.inbox)
	const marker = "+delivered candidate diff"
	requests := make(chan control.Request, 1)
	release := make(chan struct{}, 1)
	d.SetCommandHandler(func(ctx context.Context, request control.Request) (json.RawMessage, error) {
		requests <- request
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return json.Marshal(control.FinalizationReport{
			Task: plan, Accepted: true, Diff: control.FinalizationDiffPage{Content: marker},
		})
	})
	finished := make(chan error, 1)
	go func() { finished <- d.Run() }()
	t.Cleanup(func() {
		d.Stop()
		select {
		case err := <-finished:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(time.Second):
			t.Error("dashboard did not stop")
		}
	})
	see := func(want string) string {
		t.Helper()
		deadline := time.Now().Add(time.Second)
		for {
			rendered := readDashboardScreenText(d, screen)
			if strings.Contains(rendered, want) {
				return rendered
			}
			if time.Now().After(deadline) {
				t.Fatalf("dashboard did not display %q", want)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	screen.InjectKey(tcell.KeyRune, 'f', tcell.ModNone)
	request := receivePlanReviewRequest(t, requests)
	if request.Operation != "finalization.inspect" || request.PlanID != plan.ID || request.ExpectedVersion != 1 {
		t.Fatalf("unexpected finalization inspection request: %+v", request)
	}
	d.QueueUpdateDraw(func() {
		// A reorder moves the delivered row without changing the selection by ID.
		snapshot["execution_plans"] = []model.Record{savedOther, savedPlan}
		snapshot["sessions"] = []model.Record{record("run", model.Attempt{
			AttemptID: "run", ProjectID: plan.ProjectID, Task: other.ID, Role: "code", Status: "running",
		})}
		d.Present(snapshot)
	})
	release <- struct{}{}
	rendered := see(marker)
	if strings.Contains(rendered, "Approve local finalization") {
		t.Fatal("completed plan report offered finalization approval")
	}
	screen.InjectKey(tcell.KeyEscape, 0, tcell.ModNone)
	see("Fixture repository")

	screen.InjectKey(tcell.KeyRune, 'f', tcell.ModNone)
	receivePlanReviewRequest(t, requests)
	screen.InjectKey(tcell.KeyRune, '?', tcell.ModNone)
	see("Keyboard instructions")
	release <- struct{}{}
	deadline := time.Now().Add(time.Second)
	for {
		var pending bool
		d.QueueUpdateDraw(func() { pending = d.finalizationRequest != "" })
		if !pending {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("finalization response did not complete")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if rendered := readDashboardScreenText(d, screen); !strings.Contains(rendered, "Keyboard instructions") {
		t.Fatal("late finalization response replaced keyboard help")
	}

	screen.InjectKey(tcell.KeyEscape, 0, tcell.ModNone)
	see("Fixture repository")
	screen.InjectKey(tcell.KeyRune, 'f', tcell.ModNone)
	receivePlanReviewRequest(t, requests)
	screen.InjectKey(tcell.KeyUp, 0, tcell.ModNone)
	deadline = time.Now().Add(time.Second)
	for {
		var selectedOther, pending bool
		d.QueueUpdateDraw(func() {
			selectedOther = d.inboxRows[d.inbox.GetCurrentItem()].taskID == other.ID
			pending = d.finalizationRequest != ""
		})
		if selectedOther {
			release <- struct{}{}
			if pending {
				t.Fatal("moving the Inbox highlight kept the previous plan's inspection active")
			}
			break
		}
		if time.Now().After(deadline) {
			release <- struct{}{}
			t.Fatal("Inbox highlight did not move to the other plan")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if rendered := readDashboardScreenText(d, screen); !strings.Contains(rendered, "Fixture repository") {
		t.Fatal("late finalization response replaced Inbox after its selection moved")
	}
}
