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

func TestWorkflowUsageAcrossForegroundRoles(t *testing.T) {
	h := newRetryHarness(t)
	const parent = "fixture-task-operation"
	ctx := WithOperation(context.Background(), parent)
	requireWorkflowSuccess(t, h.engine.Store.Put(ctx, "operations", parent, model.Operation{Kind: "task", Subject: h.task.ID}, 0))
	putFixtureAgent(t, h.engine.Store, "review", model.AgentConfig{Role: "review", Chain: []model.AgentChoice{
		{Provider: "missing-fixture", Model: "unavailable"}, {Provider: "fake", Model: "fixture-model"},
	}})

	calls := 0
	h.engine.Adapter = func(model.Provider) provider.Adapter {
		return connectionAdapterFunc(func(ctx context.Context, input provider.Input, hooks provider.Hooks) (provider.Output, error) {
			if input.Role == "finalizer" {
				return provider.Output{Text: "Fixture delivery summary."}, nil
			}
			output, err := (fakeAgent{9}).Run(ctx, input, hooks)
			if input.Role == "code" {
				calls++
				total := int64(100)
				if calls == 2 {
					if input.SessionID != "coder" {
						t.Errorf("repair did not resume coding session: %q", input.SessionID)
					}
					total = 140
				}
				output.Usage = &model.Usage{Scope: "session", TotalTokens: &total}
			}
			return output, err
		})
	}
	stages := []struct{ stage, role, purpose string }{
		{"planning", "plan", ""}, {"coding", "code", ""}, {"review", "review", "primary"},
		{"repair", "code", ""}, {"submitting", "finalizer", "local_delivery_summary"},
	}
	attempts := make(map[string]string)
	for _, fixture := range stages {
		h.task.Stage = fixture.stage
		output, err := h.engine.agent(ctx, h.project, h.task, provider.Input{
			CWD: h.cwd, Role: fixture.role, Purpose: fixture.purpose, Prompt: "fixture work", ReadOnly: fixture.role != "code",
		})
		requireWorkflowSuccess(t, err)
		attempts[fixture.stage] = output.AttemptID
		if fixture.stage == "repair" {
			_, finish, err := h.engine.verificationBudget(ctx, h.project, h.task)
			requireWorkflowSuccess(t, err)
			requireWorkflowSuccess(t, finish())
		}
	}

	usage, err := h.engine.Store.TaskUsage(ctx, h.task.ID)
	if err != nil || usage.Attempts != len(stages) || usage.PreflightFailures != 1 || usage.VerificationRuns != 1 ||
		usage.TotalTokens != 140 || usage.UnknownTokenAttempts != 3 || usage.UnknownCostAttempts != 5 {
		t.Fatalf("foreground usage: %+v (%v)", usage, err)
	}
	for _, entry := range usage.Entries {
		if entry.OperationID != parent || entry.Stage == "" || entry.PlanVersion != h.task.PlanVersion {
			t.Fatalf("workflow entry missing attribution: %+v", entry)
		}
		switch entry.Kind {
		case "preflight":
			if entry.Provider != "missing-fixture" || entry.Stage != "review" || entry.Delta == nil ||
				entry.Delta.Cost == nil || *entry.Delta.Cost != 0 {
				t.Fatalf("incorrect skipped-route attribution: %+v", entry)
			}
		case "verification":
			if entry.Stage != "repair" || entry.Delta != nil {
				t.Fatalf("incorrect deterministic verification attribution: %+v", entry)
			}
		default:
			if entry.AttemptID != attempts[entry.Stage] {
				t.Fatalf("wrong provider attempt for stage: %+v", entry)
			}
			if entry.Stage == "repair" && (entry.ResumedFromAttemptID != attempts["coding"] || entry.Delta == nil ||
				entry.Delta.TotalTokens == nil || *entry.Delta.TotalTokens != 40) {
				t.Fatalf("repair delta or lineage missing: %+v", entry)
			}
		}
	}
}
