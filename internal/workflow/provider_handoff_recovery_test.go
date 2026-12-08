package workflow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"whirlwind/internal/model"
	"whirlwind/internal/provider"
	"whirlwind/internal/store"
)

const (
	handoffFixtureModel       = "fixture-model"
	handoffAbandonedSession   = "abandoned-primary-session"
	handoffCompletedCriterion = "Earlier acceptance criterion verified"
	handoffCurrentBlocker     = "Keep the remaining result check open"
	handoffOperatorAnswer     = "Keep the fixture output in plain text"
	handoffFallbackProvider   = "handoff-fallback"
	handoffRemainingFile      = "remaining.go"
)

func TestApprovedPlanHandoffAfterProviderChange(t *testing.T) {
	ctx := context.Background()
	engine, task := approvedProviderHandoffFixture(t)
	interrupted := errors.New("fixture interrupted before completing the remaining unit")
	engine.Adapter = func(source model.Provider) provider.Adapter {
		return connectionAdapterFunc(func(_ context.Context, input provider.Input, _ provider.Hooks) (provider.Output, error) {
			if source.ID != "fake" || input.SessionID != "" {
				t.Errorf("unexpected provider or session before restart: %q, %q", source.ID, input.SessionID)
			}
			if input.UnitID == "remaining" {
				output := handoffFixtureOutput(3)
				output.SessionID = handoffAbandonedSession
				return output, interrupted
			}
			err := os.WriteFile(filepath.Join(input.CWD, resultFile), []byte("checkpoint contents"), 0600)
			return handoffFixtureOutput(7), err
		})
	}
	stepErr := engine.Step(ctx, task.ID)
	assertInterruptedHandoffAttempt(t, engine.Store, stepErr, interrupted)
	checkpoint := readHandoffFixtureRecord[model.Unit](t, engine.Store, "units", unitKey(task.ID, task.PlanVersion, "completed"))
	if checkpoint.Stage != "integrated" || checkpoint.Commit == "" {
		t.Fatalf("completed unit has no integrated checkpoint: %+v", checkpoint)
	}
	setHandoffFixtureGlobalStop(t, engine, true)

	requireWorkflowSuccess(t, engine.Store.Close())
	database, err := store.Open(filepath.Join(engine.Root, "state.db"))
	requireWorkflowSuccess(t, err)
	t.Cleanup(func() { _ = database.Close() })
	restarted := New(database, engine.GitHub, engine.Root)
	restarted.codingCheckRunner = engine.codingCheckRunner
	restarted.PlansRoot = engine.PlansRoot
	primary := readHandoffFixtureRecord[model.Provider](t, database, "providers", "fake")
	record, err := database.Get(ctx, "providers", primary.ID)
	requireWorkflowSuccess(t, err)
	primary.Available = false
	requireWorkflowSuccess(t, database.Put(ctx, "providers", primary.ID, primary, record.Version))

	var launches []string
	var fallbackPrompt string
	restarted.Adapter = func(source model.Provider) provider.Adapter {
		return connectionAdapterFunc(func(_ context.Context, input provider.Input, _ provider.Hooks) (provider.Output, error) {
			launches = append(launches, source.ID+":"+input.UnitID)
			fallbackPrompt = input.Prompt
			assertProviderHandoffInput(t, source, input, task, checkpoint)
			assertHandoffFixtureBudget(t, database, task.ID, 10, 10, 10)
			err := os.WriteFile(filepath.Join(input.CWD, handoffRemainingFile), []byte("package fixture\n"), 0600)
			return handoffFixtureOutput(2), err
		})
	}
	requireWorkflowSuccess(t, restarted.Step(ctx, task.ID))
	paused, version, err := localStoredTaskRecord(ctx, database, task.ID)
	requireWorkflowSuccess(t, err)
	if paused.Stage != "paused" || paused.Error != model.GlobalRunnerStopReason || len(launches) != 0 {
		t.Fatalf("global stop did not survive restart: stage=%q reason=%q launches=%v", paused.Stage, paused.Error, launches)
	}
	requireWorkflowSuccess(t, restarted.SetPlanPaused(ctx, task.ID, version, true))
	setHandoffFixtureGlobalStop(t, restarted, false)
	requireWorkflowSuccess(t, restarted.Step(ctx, task.ID))
	paused, version, err = localStoredTaskRecord(ctx, database, task.ID)
	requireWorkflowSuccess(t, err)
	if paused.Stage != "paused" || paused.Error != "Paused by user" || len(launches) != 0 {
		t.Fatalf("enabling runners ignored manual pause: stage=%q reason=%q launches=%v", paused.Stage, paused.Error, launches)
	}
	assertHandoffFixtureBudget(t, database, task.ID, 10, 0, 20)
	requireWorkflowSuccess(t, restarted.SetPlanPaused(ctx, task.ID, version, false))
	requireWorkflowSuccess(t, restarted.Step(ctx, task.ID))
	assertHandoffWaitsForEvidenceRepair(t, database, task.ID)
	if !reflect.DeepEqual(launches, []string{handoffFallbackProvider + ":remaining"}) {
		t.Fatalf("expected a single fallback launch for the remaining unit, got %v", launches)
	}
	current, _, err := localStoredTaskRecord(ctx, database, task.ID)
	requireWorkflowSuccess(t, err)
	if current.PlanVersion != task.PlanVersion || !reflect.DeepEqual(current.PlanDocument, task.PlanDocument) {
		t.Fatalf("fallback changed the approved plan document: before=%+v after=%+v", task.PlanDocument, current.PlanDocument)
	}
	preserved := readHandoffFixtureRecord[model.Unit](t, database, "units", unitKey(task.ID, task.PlanVersion, "completed"))
	remaining := readHandoffFixtureRecord[model.Unit](t, database, "units", unitKey(task.ID, task.PlanVersion, "remaining"))
	if !reflect.DeepEqual(preserved, checkpoint) || remaining.Stage != "integrated" || remaining.Commit == "" {
		t.Fatalf("fallback changed the completed checkpoint or failed to integrate the remaining unit: first=%+v second=%+v", preserved, remaining)
	}
	attempt := readHandoffFixtureRecord[model.Attempt](t, database, "sessions", remaining.AttemptID)
	assertQueueEntry(t, attempt, 2, 2)
	if attempt.Provider != handoffFallbackProvider || attempt.Owner != restarted.Owner() || attempt.PolicyHash != task.PlanDocument.PolicyHash {
		t.Fatalf("fallback attempt lost its provider, owner, or policy identity: %+v", attempt)
	}
	assertAttemptContextPack(t, database, attempt.AttemptID, fallbackPrompt)
	assertHandoffFixtureBudget(t, database, task.ID, 12, 0, 18)
}

func assertInterruptedHandoffAttempt(t *testing.T, database *store.Store, stepErr, interrupted error) {
	t.Helper()
	attempts := storedRuntimeMatrixAttempts(t, database, "code")
	// errors.Is alone also matches when finalization joins a second error.
	if !errors.Is(stepErr, interrupted) || stepErr.Error() != interrupted.Error() {
		t.Fatalf("first step returned %q (persistence error: %t), want only %q; saved attempts: %+v",
			stepErr, errors.Is(stepErr, store.ErrPersistence), interrupted, attempts)
	}
	if len(attempts) != 2 {
		t.Fatalf("first step returned %q and saved %d attempts, want two: %+v", stepErr, len(attempts), attempts)
	}
	for _, attempt := range attempts {
		if attempt.UnitID != "remaining" {
			continue
		}
		if attempt.Provider != "fake" || attempt.Status != "failed" || !attempt.Finished || attempt.Success == nil || *attempt.Success ||
			attempt.ProcessState != "adapter_exited" || attempt.SessionID != handoffAbandonedSession || attempt.OutputArtifact == "" {
			t.Fatalf("first step returned %q without finalizing the interrupted primary attempt: %+v", stepErr, attempt)
		}
		return
	}
	t.Fatalf("first step returned %q without saving an attempt for the remaining unit: %+v", stepErr, attempts)
}

func approvedProviderHandoffFixture(t *testing.T) (*Engine, model.ExecutionPlan) {
	t.Helper()
	ctx := context.Background()
	t.Setenv("WHIRLWIND_OPENSHELL_CLI", "")
	t.Setenv("WHIRLWIND_OPENSHELL_IMAGE", "")
	t.Setenv("WHIRLWIND_OPENSHELL_PROXY_TOKEN", "")
	engine, task, _ := testEngine(t)
	project, err := engine.Project(ctx, task.ProjectID)
	requireWorkflowSuccess(t, err)
	fallback := model.Provider{ID: handoffFallbackProvider, Kind: "acp", Available: true, Capabilities: []string{"code"}}
	requireWorkflowSuccess(t, engine.Store.Put(ctx, "providers", fallback.ID, fallback, 0))
	putFixtureAgent(t, engine.Store, "code", model.AgentConfig{Role: "code", Chain: []model.AgentChoice{
		{Provider: "fake", Model: handoffFixtureModel}, {Provider: fallback.ID, Model: handoffFixtureModel},
	}})
	units := []model.Unit{
		{ID: "completed", Objective: "Create the checkpoint file", AllowedPaths: []string{resultFile}},
		{ID: "remaining", Objective: "Create the remaining result", AllowedPaths: []string{handoffRemainingFile}, Dependencies: []string{"completed"}},
	}
	task = approveCheckpointPlan(t, engine, project, task, units)
	_, version, err := localStoredTaskRecord(ctx, engine.Store, task.ID)
	requireWorkflowSuccess(t, err)
	task.Budget = &model.BudgetPolicy{MaxAttempts: 10, MaxRuntimeSeconds: 3600, MaxTokens: 30, AttemptTokens: 10, VerificationAttempts: 1, VerificationRuntimeSeconds: 60}
	task.Handoff.CompletedCriteria = []string{handoffCompletedCriterion}
	task.Handoff.FailingTests = []string{handoffCurrentBlocker}
	requireWorkflowSuccess(t, engine.Store.Put(ctx, "execution_plans", task.ID, task, version))
	decision := model.QuestionSet{ID: "scope-clarification", TaskID: task.ID, PlanVersion: task.PlanVersion, Status: "answered",
		Questions: []model.Question{{ID: "format", Text: "Which output format should be kept?"}}, Answers: map[string]string{"format": handoffOperatorAnswer}}
	requireWorkflowSuccess(t, engine.Store.Put(ctx, "questions", decision.ID, decision, 0))
	return engine, task
}

func assertProviderHandoffInput(t *testing.T, source model.Provider, input provider.Input, task model.ExecutionPlan, checkpoint model.Unit) {
	t.Helper()
	if source.ID != handoffFallbackProvider || input.Model != handoffFixtureModel || input.SessionID != "" || input.UnitID != "remaining" {
		t.Errorf("fallback did not start fresh in the remaining scope: provider=%q model=%q session=%q unit=%q", source.ID, input.Model, input.SessionID, input.UnitID)
	}
	if !reflect.DeepEqual(input.Policy.AllowedPaths, []string{"**"}) {
		t.Errorf("fallback write scope = %v, want the approved project-wide scope", input.Policy.AllowedPaths)
	}
	for _, required := range []string{task.Plan.Objective, task.PlanDocument.ApprovedHash, task.Plan.Scope[0], handoffCompletedCriterion, handoffCurrentBlocker, handoffOperatorAnswer} {
		if !strings.Contains(input.Prompt, required) {
			t.Errorf("fallback prompt lost %q", required)
		}
	}
	contents, err := os.ReadFile(filepath.Join(input.CWD, resultFile))
	if err != nil || string(contents) != "checkpoint contents" {
		t.Errorf("fallback worktree lost completed checkpoint %s: %q, %v", checkpoint.Commit, contents, err)
	}
}

func assertHandoffWaitsForEvidenceRepair(t *testing.T, database *store.Store, taskID string) {
	t.Helper()
	current, _, err := localStoredTaskRecord(t.Context(), database, taskID)
	requireWorkflowSuccess(t, err)
	if current.Stage != "repair" || current.ChecksPassed || current.VerificationID != "" ||
		!strings.Contains(current.Error, "TDD evidence is missing or stale for "+handoffRemainingFile) {
		t.Fatalf("expected evidence repair before verification: stage=%q, checks=%t, verification=%q, error=%q",
			current.Stage, current.ChecksPassed, current.VerificationID, current.Error)
	}
}

func assertHandoffFixtureBudget(t *testing.T, database *store.Store, taskID string, known, reserved, remaining int64) {
	t.Helper()
	recovery, err := store.ReadTaskRecovery(context.Background(), database.DB, taskID)
	budget := recovery.Budget
	if err != nil || budget.KnownTokens != known || budget.ReservedTokens != reserved || budget.RemainingTokens == nil || *budget.RemainingTokens != remaining {
		t.Errorf("saved budget: got %+v (%v), want %d known, %d reserved, %d remaining", budget, err, known, reserved, remaining)
	}
}

func setHandoffFixtureGlobalStop(t *testing.T, engine *Engine, stopped bool) {
	t.Helper()
	ctx := context.Background()
	record, err := engine.Store.Get(ctx, "settings", "global")
	requireWorkflowSuccess(t, err)
	_, err = engine.SetRunnersStopped(ctx, record.Version, stopped)
	requireWorkflowSuccess(t, err)
}

func readHandoffFixtureRecord[T any](t *testing.T, database *store.Store, kind, id string) T {
	t.Helper()
	record, err := database.Get(context.Background(), kind, id)
	requireWorkflowSuccess(t, err)
	value, err := store.Decode[T](record)
	requireWorkflowSuccess(t, err)
	return value
}

func handoffFixtureOutput(tokens int64) provider.Output {
	return provider.Output{Text: "fixture output", Tokens: &tokens}
}
