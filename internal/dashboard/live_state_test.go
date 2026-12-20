package dashboard

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"whirlwind/internal/control"
	"whirlwind/internal/model"
)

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
