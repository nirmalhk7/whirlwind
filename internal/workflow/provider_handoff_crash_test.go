package workflow

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"whirlwind/internal/model"
	"whirlwind/internal/provider"
	"whirlwind/internal/store"
)

const (
	handoffCrashRoot = "WHIRLWIND_TEST_HANDOFF_CRASH_ROOT"
	handoffCrashTask = "WHIRLWIND_TEST_HANDOFF_CRASH_TASK"
	handoffCrashExit = 42
)

func TestApprovedPlanHandoffAfterSupervisorCrash(t *testing.T) {
	ctx := context.Background()
	prior, task := approvedProviderHandoffFixture(t)
	planKey := fmt.Sprintf("%s:%d", task.ID, task.PlanVersion)
	frozen, err := prior.Store.Get(ctx, "plan_versions", planKey)
	requireWorkflowSuccess(t, err)
	requireWorkflowSuccess(t, prior.Store.Close())
	crashHandoffFixture(t, prior.Root, task.ID)

	database, err := store.Open(filepath.Join(prior.Root, "state.db"))
	requireWorkflowSuccess(t, err)
	t.Cleanup(func() { _ = database.Close() })
	restarted := New(database, prior.GitHub, prior.Root)
	restarted.codingCheckRunner = prior.codingCheckRunner
	restarted.PlansRoot = prior.PlansRoot
	interrupted := recoverCrashedHandoff(t, restarted, task)
	checkpoint := readHandoffFixtureRecord[model.Unit](t, database, "units", unitKey(task.ID, task.PlanVersion, "completed"))
	if checkpoint.Stage != "integrated" || checkpoint.Commit == "" {
		t.Fatalf("crash lost the completed checkpoint: %+v", checkpoint)
	}
	primaryRecord, err := database.Get(ctx, "providers", "fake")
	requireWorkflowSuccess(t, err)
	primary, err := store.Decode[model.Provider](primaryRecord)
	requireWorkflowSuccess(t, err)
	primary.Available = false
	requireWorkflowSuccess(t, database.Put(ctx, "providers", primary.ID, primary, primaryRecord.Version))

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
	if !restarted.settings(ctx).Stopped || len(launches) != 0 {
		t.Fatalf("global stop did not survive the crash: launches=%v", launches)
	}
	setHandoffFixtureGlobalStop(t, restarted, false)
	requireWorkflowSuccess(t, restarted.Step(ctx, task.ID))
	paused, version, err := localStoredTaskRecord(ctx, database, task.ID)
	requireWorkflowSuccess(t, err)
	if paused.Stage != "paused" || paused.Error != "Paused by user" || len(launches) != 0 {
		t.Fatalf("manual pause did not survive the crash and runner enable: stage=%q reason=%q launches=%v", paused.Stage, paused.Error, launches)
	}
	requireWorkflowSuccess(t, restarted.SetPlanPaused(ctx, task.ID, version, false))
	if err := restarted.Step(ctx, task.ID); !errors.Is(err, store.ErrBudgetExceeded) || len(launches) != 0 {
		t.Fatalf("uncertain consumption must block fallback admission: err=%v launches=%v", err, launches)
	}
	assertCrashHandoffUncertainBudget(t, database, task.ID)
	// The fixture has reaped its worker and can account for that attempt's usage.
	tokens, elapsed := int64(3), int64(5)
	changes, err := database.ReconciliationChanges(ctx, task.ID, interrupted.AttemptID, &model.Usage{Scope: "attempt", TotalTokens: &tokens}, &elapsed)
	requireWorkflowSuccess(t, err)
	requireWorkflowSuccess(t, database.Write(ctx, changes, nil))
	assertHandoffFixtureBudget(t, database, task.ID, 10, 0, 20)

	if err := restarted.Step(ctx, task.ID); err == nil || !strings.Contains(err.Error(), "TDD evidence is missing or stale for "+handoffRemainingFile) {
		t.Fatalf("expected the post-integration TDD gate: %v", err)
	}
	if !reflect.DeepEqual(launches, []string{handoffFallbackProvider + ":remaining"}) {
		t.Fatalf("expected only the remaining unit to start on fallback, got %v", launches)
	}
	attempt := assertCrashHandoffLineage(t, database, task, frozen, checkpoint)
	assertQueueEntry(t, attempt, 2, 2)
	if attempt.Owner != restarted.Owner() {
		t.Fatalf("fallback attempt owner = %q, want %q", attempt.Owner, restarted.Owner())
	}
	assertAttemptContextPack(t, database, attempt.AttemptID, fallbackPrompt)
	assertHandoffFixtureBudget(t, database, task.ID, 12, 0, 18)
}

func crashHandoffFixture(t *testing.T, root, taskID string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	executable, err := os.Executable()
	requireWorkflowSuccess(t, err)
	child := exec.CommandContext(ctx, executable, "-test.run=^TestProviderHandoffCrashPeer$")
	child.Env = append(os.Environ(), handoffCrashRoot+"="+root, handoffCrashTask+"="+taskID)
	output, err := child.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != handoffCrashExit {
		t.Fatalf("fixture did not exit inside the primary adapter: %v\n%s", err, output)
	}
}

func TestProviderHandoffCrashPeer(t *testing.T) {
	root := os.Getenv(handoffCrashRoot)
	if root == "" {
		t.Skip("runs only in the handoff crash fixture process")
	}
	ctx := context.Background()
	taskID := os.Getenv(handoffCrashTask)
	database, err := store.Open(filepath.Join(root, "state.db"))
	requireWorkflowSuccess(t, err)
	engine := New(database, fakeGitHub{}, root)
	engine.codingCheckRunner = cleanCodingQltyScan
	engine.PlansRoot = filepath.Join(root, "plan_versions")
	engine.Adapter = func(source model.Provider) provider.Adapter {
		return connectionAdapterFunc(func(_ context.Context, input provider.Input, _ provider.Hooks) (provider.Output, error) {
			if source.ID != "fake" || input.SessionID != "" {
				return provider.Output{}, errors.New("expected an inert primary adapter with no native session")
			}
			switch input.UnitID {
			case "completed":
				err := os.WriteFile(filepath.Join(input.CWD, resultFile), []byte("checkpoint contents"), 0600)
				return handoffFixtureOutput(7), err
			case "remaining":
				_, version, err := localStoredTaskRecord(ctx, database, taskID)
				if err != nil {
					return provider.Output{}, err
				}
				if err := engine.SetPlanPaused(ctx, taskID, version, true); err != nil {
					return provider.Output{}, err
				}
				settings, err := database.Get(ctx, "settings", "global")
				if err != nil {
					return provider.Output{}, err
				}
				if _, err := engine.SetRunnersStopped(ctx, settings.Version, true); err != nil {
					return provider.Output{}, err
				}
				// Leave the attempt, reservation, and leases for startup recovery.
				os.Exit(handoffCrashExit)
			}
			return provider.Output{}, errors.New("unexpected unit in the crash fixture")
		})
	}
	t.Fatalf("fixture step returned before the forced exit: %v", engine.Step(ctx, taskID))
}

func recoverCrashedHandoff(t *testing.T, engine *Engine, task model.ExecutionPlan) model.Attempt {
	t.Helper()
	ctx := context.Background()
	database := engine.Store
	attempts := storedRuntimeMatrixAttempts(t, database, "code")
	var interrupted model.Attempt
	for _, attempt := range attempts {
		if attempt.UnitID == "remaining" {
			interrupted = attempt
		}
	}
	if len(attempts) != 2 || interrupted.Provider != "fake" || interrupted.Status != "running" || interrupted.ProcessState != "adapter_running" ||
		interrupted.Finished || interrupted.Owner == "" || interrupted.Owner == engine.Owner() || interrupted.SessionID != "" || interrupted.OutputArtifact != "" {
		t.Fatalf("expected a still-running primary attempt with no native session: %+v", attempts)
	}
	assertHandoffFixtureBudget(t, database, task.ID, 7, 10, 13)
	requireWorkflowSuccess(t, database.RecoverInterrupted(ctx, engine.Owner()))
	recovered := readHandoffFixtureRecord[model.Attempt](t, database, "sessions", interrupted.AttemptID)
	if !recovered.Finished || recovered.Status != "interrupted" || recovered.Owner != interrupted.Owner || recovered.SessionID != "" {
		t.Fatalf("startup recovery lost interrupted attempt identity: %+v", recovered)
	}
	reservation := readHandoffFixtureRecord[model.BudgetReservation](t, database, "budget_reservations", interrupted.AttemptID)
	if reservation.Status != "uncertain" || reservation.Owner != interrupted.Owner || reservation.TaskID != task.ID || reservation.Tokens != 10 {
		t.Fatalf("startup recovery lost the interrupted attempt's reservation: %+v", reservation)
	}
	assertCrashHandoffUncertainBudget(t, database, task.ID)
	return recovered
}

func assertCrashHandoffUncertainBudget(t *testing.T, database *store.Store, taskID string) {
	t.Helper()
	recovery, err := store.ReadTaskRecovery(context.Background(), database.DB, taskID)
	requireWorkflowSuccess(t, err)
	budget := recovery.Budget
	if budget.KnownTokens != 7 || budget.ReservedTokens != 10 || budget.UnknownTokenAttempts != 1 || budget.UncertainReservations != 1 || budget.RemainingTokens != nil {
		t.Fatalf("startup recovery must preserve consumption and unresolved allowance: %+v", budget)
	}
}

func assertCrashHandoffLineage(t *testing.T, database *store.Store, task model.ExecutionPlan, frozen model.Record, checkpoint model.Unit) model.Attempt {
	t.Helper()
	ctx := context.Background()
	current, _, err := localStoredTaskRecord(ctx, database, task.ID)
	requireWorkflowSuccess(t, err)
	if current.Plan == nil || current.PlanVersion != task.PlanVersion || !reflect.DeepEqual(current.PlanDocument, task.PlanDocument) || !reflect.DeepEqual(current.Plan.Approval, task.Plan.Approval) || !reflect.DeepEqual(current.Selection, task.Selection) {
		t.Fatalf("fallback changed the approved plan or selection: %+v", current)
	}
	reloaded, err := database.Get(ctx, "plan_versions", frozen.ID)
	requireWorkflowSuccess(t, err)
	if !reflect.DeepEqual(reloaded, frozen) {
		t.Fatalf("frozen plan version was rewritten during recovery: version %d became %d", frozen.Version, reloaded.Version)
	}
	preserved := readHandoffFixtureRecord[model.Unit](t, database, "units", unitKey(task.ID, task.PlanVersion, "completed"))
	remaining := readHandoffFixtureRecord[model.Unit](t, database, "units", unitKey(task.ID, task.PlanVersion, "remaining"))
	if !reflect.DeepEqual(preserved, checkpoint) || remaining.Stage != "integrated" || remaining.Commit == "" {
		t.Fatalf("fallback changed the checkpoint or failed to integrate the remaining unit: first=%+v second=%+v", preserved, remaining)
	}
	attempt := readHandoffFixtureRecord[model.Attempt](t, database, "sessions", remaining.AttemptID)
	if attempt.Provider != handoffFallbackProvider || attempt.PlanVersion != task.PlanVersion || attempt.PolicyHash != task.PlanDocument.PolicyHash || attempt.RequestedSessionID != "" || attempt.ResumedFromAttemptID != "" {
		t.Fatalf("fallback attempt lost frozen provenance or reused a session: %+v", attempt)
	}
	return attempt
}
