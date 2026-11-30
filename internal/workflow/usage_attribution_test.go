package workflow

import (
	"testing"

	"whirlwind/internal/model"
	"whirlwind/internal/provider"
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
