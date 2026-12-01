package workflow

import (
	"context"
	"testing"

	"whirlwind/internal/model"
	"whirlwind/internal/provider"
	"whirlwind/internal/store"
)

func TestUsageAttributionDistinguishesCodingAndRepair(t *testing.T) {
	chosen := model.Provider{ID: "synthetic"}
	run := &agentRun{
		project: model.Project{ID: "project"},
		task:    model.ExecutionPlan{ID: "task", PlanVersion: 3, Stage: "coding"},
		input:   provider.Input{Role: "code", Purpose: "integration", OperationID: "parent", UnitID: "unit"},
	}
	attempt := &agentAttempt{agentRun: run, chosen: chosen, id: "coding"}
	coding := attempt.finalUsageEntry(provider.Output{}, 20)

	run.task.Stage = "repair"
	run.input.Purpose, run.input.UnitID = "", ""
	attempt.id = "failed-route"
	preflight := preflightUsageEntry(run, attempt, chosen)
	attempt.id = "repair"
	repair := attempt.finalUsageEntry(provider.Output{}, 30)

	if coding.Stage != "coding" || coding.Purpose != "integration" || coding.UnitID != "unit" || coding.OperationID != "parent" {
		t.Fatalf("coding attribution: %+v", coding)
	}
	if repair.Role != "code" || repair.Stage != "repair" || repair.OperationID != "parent" || repair.Usage != nil {
		t.Fatalf("repair attribution and unknown usage: %+v", repair)
	}
	if preflight.Kind != "preflight" || preflight.Stage != "repair" || preflight.OperationID != "parent" || preflight.PlanVersion != 3 {
		t.Fatalf("failed route attribution: %+v", preflight)
	}
	if preflight.Usage == nil || preflight.Usage.Cost == nil || *preflight.Usage.Cost != 0 {
		t.Fatalf("preflight must retain explicit zero spend: %+v", preflight.Usage)
	}
}

func TestRepairAdmissionPersistsUsageAttribution(t *testing.T) {
	h := newRetryHarness(t)
	const operationID = "root-operation"
	operation := model.Operation{Kind: "task", Subject: h.task.ID}
	ctx := WithOperation(context.Background(), operationID)
	if err := h.engine.Store.Put(ctx, "operations", operationID, operation, 0); err != nil {
		t.Fatal(err)
	}
	h.task.Stage, h.task.PlanVersion = "repair", 3
	out, err := h.engine.agent(ctx, h.project, h.task, provider.Input{Role: "code", Purpose: "integration", UnitID: "unit", CWD: h.cwd, Prompt: "finish"})
	if err != nil {
		t.Fatal(err)
	}
	record, err := h.engine.Store.Get(ctx, "budget_reservations", out.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	r, err := store.Decode[model.BudgetReservation](record)
	if err != nil {
		t.Fatal(err)
	}
	if r.TaskID != h.task.ID || r.ProjectID != h.project.ID || r.Role != "code" || r.Stage != "repair" ||
		r.OperationID != operationID || r.Purpose != "integration" || r.UnitID != "unit" || r.PlanVersion != 3 {
		t.Fatalf("repair reservation lost attribution: %+v", r)
	}
}
