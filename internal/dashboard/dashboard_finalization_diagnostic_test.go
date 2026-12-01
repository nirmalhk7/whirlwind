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
