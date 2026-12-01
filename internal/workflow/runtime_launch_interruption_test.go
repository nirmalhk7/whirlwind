package workflow

import (
	"bufio"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"whirlwind/internal/execution"
	"whirlwind/internal/model"
	"whirlwind/internal/process"
	"whirlwind/internal/provider"
	"whirlwind/internal/store"
)

func TestLaunchCheckpointWriteFailurePreventsAdapterStart(t *testing.T) {
	ctx := t.Context()
	engine, task, cwd := testEngine(t)
	project := loadActionTestProject(t, engine, task)
	attempt := newLeaseTestAttempt(engine, task, project, cwd, "launch-checkpoint-failure")
	requireWorkflowSuccess(t, engine.Store.Put(ctx, "budget_reservations", attempt.id, model.BudgetReservation{RuntimeSeconds: 60}, 0))
	requireWorkflowSuccess(t, attempt.launch())
	_, err := engine.Store.DB.ExecContext(ctx, `CREATE TRIGGER fail_adapter_start BEFORE UPDATE ON resources
		WHEN NEW.kind = 'sessions' AND json_extract(NEW.data, '$.process_state') = 'adapter_running'
		BEGIN SELECT RAISE(ABORT, 'injected launch checkpoint failure'); END`)
	requireWorkflowSuccess(t, err)

	launches := 0
	engine.Adapter = func(model.Provider) provider.Adapter {
		launches++
		return fakeAgent{9}
	}
	_, err = attempt.execute()
	if !errors.Is(err, store.ErrPersistence) || !strings.Contains(err.Error(), "injected launch checkpoint failure") {
		t.Fatalf("launch did not report the failed checkpoint: %v", err)
	}
	if state := storedAttempt(t, engine, attempt.id); launches != 0 || state.ProcessState != "starting" || state.Finished {
		t.Fatalf("failed launch left adapter calls=%d, state=%s, finished=%t", launches, state.ProcessState, state.Finished)
	}
}

func TestInterruptedRegisteredLaunchPreservesApprovedWorkAndBlocksReplay(t *testing.T) {
	ctx := t.Context()
	engine, task, project, ready := approvedUnitCheckpointFixture(t)
	approved, err := engine.ReadLocalPlan(ctx, task.ID)
	requireWorkflowSuccess(t, err)
	requireWorkflowSuccess(t, engine.prepareWorkspace(ctx, project, &task))
	unit := &task.Plan.Units[ready[0]]
	run := &unitRun{Engine: engine, ctx: ctx, project: project, task: task, unit: unit}
	requireWorkflowSuccess(t, run.prepareWorktree())
	requireWorkflowSuccess(t, run.persistUnitStart())

	attempt := newLeaseTestAttempt(engine, task, project, unit.Worktree, "interrupted-registered-launch")
	attempt.input.UnitID = unit.ID
	requireWorkflowSuccess(t, attempt.launch())
	requireWorkflowSuccess(t, attempt.updateProcessState(ctx, "adapter_running"))
	const actionID = "fixture-write"
	requireWorkflowSuccess(t, attempt.saveEvent(persistedActionStartedKind, map[string]string{
		"action_id": actionID, "method": "fs/write_text_file",
	}))

	registry := filepath.Join(engine.Root, "processes")
	t.Setenv("WHIRLWIND_PROCESS_REGISTRY", registry)
	marker := filepath.Join(unit.Worktree, unit.AllowedPaths[0])
	stop := startInterruptibleLaunchFixture(t, marker)
	before := persistInterruptedLaunchFixture(t, attempt)
	checkpoint, err := engine.Store.Get(ctx, "units", unitKey(task.ID, task.PlanVersion, unit.ID))
	requireWorkflowSuccess(t, err)
	replacement := newLeaseTestAttempt(engine, task, project, unit.Worktree, "replacement-while-live")
	if err := replacement.reconcilePriorRuntime(ctx, before); !errors.Is(err, execution.ErrIsolationUnverified) {
		t.Fatalf("live child did not block runtime reconciliation: %v", err)
	}

	stop()
	requireWorkflowSuccess(t, process.Reap(registry))
	report, err := process.Inspect(registry)
	requireWorkflowSuccess(t, err)
	if !report.Clean {
		t.Fatalf("fixture process registry did not drain: %+v", report)
	}
	requireWorkflowSuccess(t, replacement.reconcilePriorRuntime(ctx, before))
	restarted := reopenPortableDeliveryEngine(t, ctx, engine)
	engine.Store = restarted.Store
	recovered := storedAttempt(t, restarted, attempt.id)
	if !recovered.Finished || recovered.Status != "interrupted" || recovered.Success != nil ||
		recovered.Owner != before.Owner || recovered.ExecutionGeneration != before.ExecutionGeneration ||
		recovered.DeadlineAt != before.DeadlineAt || recovered.OutputArtifact != "" {
		t.Fatalf("restart lost interrupted launch evidence: %+v", recovered)
	}
	if err := attempt.finish(provider.Output{Text: "late fixture result"}, nil, persistedAttemptStart(before)); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("old worker result survived the ownership fence: %v", err)
	}

	replacement.Engine = restarted
	replacement.input.UnitID = unit.ID
	_, err = replacement.newAttempt(replacement.chosen)
	if !errors.Is(err, ErrActionOutcomeUncertain) || !strings.Contains(err.Error(), actionID) {
		t.Fatalf("replacement did not surface the unresolved effect for inspection: %v", err)
	}
	assertOnlyActionStartedPersisted(t, restarted.Store, attempt.id)
	sessions, err := restarted.Store.List(ctx, "sessions")
	requireWorkflowSuccess(t, err)
	if len(sessions) != 1 {
		t.Fatalf("uncertain action created a replacement session: %d sessions", len(sessions))
	}

	current, err := restarted.ReadLocalPlan(ctx, task.ID)
	requireWorkflowSuccess(t, err)
	if current.ApprovedHash == "" || current.ApprovedHash != approved.ApprovedHash || current.Content != approved.Content {
		t.Fatal("restart changed the approved plan")
	}
	persisted, err := restarted.Store.Get(ctx, "units", checkpoint.ID)
	requireWorkflowSuccess(t, err)
	body, err := os.ReadFile(marker)
	requireWorkflowSuccess(t, err)
	head := submissionGit(t, unit.Worktree, gitRevParseCommand, "HEAD")
	if persisted.Version != checkpoint.Version || string(persisted.Data) != string(checkpoint.Data) ||
		string(body) != "applied\n" || head != unit.Base {
		t.Fatalf("restart changed the unit checkpoint, applied twice, or committed uncertain work: version=%d body=%q head=%s", persisted.Version, body, head)
	}
}

// Seed the native lifecycle checkpoint for an inert child. Running the native
// sandbox itself is covered separately on hosts that support it.
func persistInterruptedLaunchFixture(t *testing.T, attempt *agentAttempt) model.Attempt {
	t.Helper()
	ctx := t.Context()
	record, err := attempt.Store.Get(ctx, "sessions", attempt.id)
	requireWorkflowSuccess(t, err)
	state, err := store.Decode[model.Attempt](record)
	requireWorkflowSuccess(t, err)
	state.RuntimeKind = "nono"
	state.LifecycleFile = filepath.Join(t.TempDir(), "nono.json")
	state.ExecutionLabelValue = execution.OpenShellExecutionLabel(state.ExecutionID, state.ExecutionGeneration)
	state.SandboxName = execution.OpenShellSandboxName(state.ExecutionID)
	state.SandboxID = "nono-" + state.ExecutionLabelValue
	writeOpenShellProof(t, state.LifecycleFile, execution.SandboxLifecycle{
		ExecutionID: state.ExecutionID, ExecutionGeneration: state.ExecutionGeneration,
		DeadlineAt: state.DeadlineAt, ExecutionLabelValue: state.ExecutionLabelValue,
		SandboxName: state.SandboxName, SandboxID: state.SandboxID,
		SandboxPhase: "Ready", SandboxHealth: "healthy", ActiveProcesses: 1,
		UpdatedAt: state.WorkerHeartbeatAt,
	})
	requireWorkflowSuccess(t, attempt.Store.Put(ctx, "sessions", attempt.id, state, record.Version))
	return state
}

func startInterruptibleLaunchFixture(t *testing.T, marker string) func() {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	cmd := process.Command(ctx, "/bin/sh", "-c", `printf 'applied\n' >> "$1" && printf 'ready\n' && IFS= read -r stop`, "fixture", marker)
	input, err := cmd.StdinPipe()
	requireWorkflowSuccess(t, err)
	output, err := cmd.StdoutPipe()
	requireWorkflowSuccess(t, err)
	requireWorkflowSuccess(t, process.Start(cmd))
	done := false
	t.Cleanup(func() {
		if !done {
			cancel()
			_ = cmd.Wait()
		}
		requireWorkflowSuccess(t, process.Forget(cmd))
	})
	ready, err := bufio.NewReader(output).ReadString('\n')
	requireWorkflowSuccess(t, err)
	if ready != "ready\n" {
		t.Fatalf("unexpected fixture readiness: %q", ready)
	}
	return func() {
		cancel()
		waitErr := cmd.Wait()
		done = true
		_ = input.Close()
		if !errors.Is(ctx.Err(), context.Canceled) || waitErr == nil {
			t.Fatalf("fixture did not stop by cancellation: context=%v wait=%v", ctx.Err(), waitErr)
		}
	}
}
