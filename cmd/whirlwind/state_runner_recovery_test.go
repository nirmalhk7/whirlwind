package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"whirlwind/internal/execution"
	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

func TestStartupReleasesProviderSlotReservedBeforeSessionWasSaved(t *testing.T) {
	for _, tc := range []struct {
		name        string
		status      string
		runtime     bool
		wantBlocked bool
	}{
		{name: "interrupted before session", status: "active"},
		{name: "reservation left by an earlier startup", status: "uncertain"},
		{name: "runtime evidence without a session", status: "uncertain", runtime: true, wantBlocked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, data, db := openBackupFixture(t)
			ctx := t.Context()
			reservation := model.BudgetReservation{
				AttemptID: "orphaned-attempt", TaskID: "previous-plan", ProjectID: "previous-project",
				Provider: "codex", Role: "code", Owner: "previous-supervisor", Pool: "codex",
				PoolConcurrency: 1, Status: tc.status, Tokens: 200, RuntimeSeconds: 60,
			}
			requireSnapshotSuccess(t, db.Put(ctx, "budget_reservations", reservation.AttemptID, reservation, 0))
			if tc.runtime {
				path := filepath.Join(data, "supervisor", "executions", reservation.AttemptID, "nono.json")
				requireSnapshotSuccess(t, os.MkdirAll(filepath.Dir(path), 0700))
				requireSnapshotSuccess(t, os.WriteFile(path, []byte("{}"), 0600))
			}
			for range 2 {
				requireSnapshotSuccess(t, (config{data: data}).initialize(ctx, db))
			}

			err := db.ReserveBudget(ctx, model.BudgetReservation{AttemptID: "new-attempt", TaskID: "new-plan",
				Owner: "new-supervisor", Pool: "codex", PoolConcurrency: 1}, model.BudgetPolicy{MaxAttempts: 3, MaxRuntimeSeconds: 60})
			if tc.wantBlocked {
				if !errors.Is(err, store.ErrPoolBusy) {
					t.Fatalf("runtime evidence should keep the slot held, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unlaunched reservation blocked an unrelated plan: %v", err)
			}
			held := readSnapshotRecord[model.BudgetReservation](t, db, "budget_reservations", reservation.AttemptID)
			if held.Status != "uncertain_released" || held.Tokens != reservation.Tokens || held.RuntimeSeconds != reservation.RuntimeSeconds {
				t.Fatalf("released reservation should retain accounting: %+v", held)
			}
		})
	}
}

func TestStartupReleasesCodexSlotOnlyForVerifiedStoppedAttempt(t *testing.T) {
	for _, tc := range []struct {
		name, status, phase, health, want string
		wrongGeneration                   bool
	}{
		{"prior interruption", "uncertain", "Stopped", "stopped", "uncertain_released", false},
		{"new interruption", "active", "Stopped", "stopped", "uncertain_released", false},
		{"live lifecycle", "uncertain", "Ready", "healthy", "uncertain", false},
		{"mismatched lifecycle", "uncertain", "Stopped", "stopped", "uncertain", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, data, db := openBackupFixture(t)
			ctx := t.Context()
			data, err := filepath.EvalSymlinks(data)
			requireSnapshotSuccess(t, err)
			const id = "interrupted-attempt"
			attempt := model.Attempt{AttemptID: id, ExecutionID: id, ExecutionGeneration: 2, RuntimeKind: "nono",
				Task: "previous-plan", ProjectID: "previous-project", Owner: "previous-supervisor",
				SandboxName: execution.OpenShellSandboxName(id), ExecutionLabelValue: execution.OpenShellExecutionLabel(id, 2),
				DeadlineAt: "2026-12-06T00:00:00Z", LifecycleFile: filepath.Join(data, "supervisor", "executions", id, "nono.json"),
				Finished: tc.status == "uncertain", Status: "interrupted"}
			attempt.SandboxID = "nono-" + attempt.ExecutionLabelValue
			if !attempt.Finished {
				attempt.Status = "running"
			}
			lifecycle := execution.SandboxLifecycle{ExecutionID: id, ExecutionGeneration: attempt.ExecutionGeneration,
				SandboxName: attempt.SandboxName, SandboxID: attempt.SandboxID, ExecutionLabelValue: attempt.ExecutionLabelValue,
				DeadlineAt: attempt.DeadlineAt, SandboxPhase: tc.phase, SandboxHealth: tc.health}
			if tc.wrongGeneration {
				lifecycle.ExecutionGeneration++
			}
			raw, err := json.Marshal(lifecycle)
			requireSnapshotSuccess(t, err)
			requireSnapshotSuccess(t, os.MkdirAll(filepath.Dir(attempt.LifecycleFile), 0700))
			requireSnapshotSuccess(t, os.WriteFile(attempt.LifecycleFile, raw, 0600))
			requireSnapshotSuccess(t, db.Put(ctx, "sessions", id, attempt, 0))
			reservation := model.BudgetReservation{AttemptID: id, TaskID: attempt.Task, ProjectID: attempt.ProjectID, Owner: attempt.Owner,
				Status: tc.status, Pool: "codex", Tokens: 200, Cost: 1.5, RuntimeUnknown: true}
			requireSnapshotSuccess(t, db.Put(ctx, "budget_reservations", id, reservation, 0))
			requireSnapshotSuccess(t, (config{data: data}).initialize(ctx, db))

			row, err := db.Get(ctx, "budget_reservations", id)
			requireSnapshotSuccess(t, err)
			got, err := store.Decode[model.BudgetReservation](row)
			requireSnapshotSuccess(t, err)
			if got.Status != tc.want || got.Tokens != reservation.Tokens || got.Cost != reservation.Cost || !got.RuntimeUnknown {
				t.Fatalf("recovered reservation = %+v, want %s with accounting retained", got, tc.want)
			}
			err = db.ReserveBudget(ctx, model.BudgetReservation{AttemptID: "new-attempt", TaskID: "new-plan",
				Owner: "new-supervisor", Pool: "codex", PoolConcurrency: 1}, model.BudgetPolicy{MaxAttempts: 3, MaxRuntimeSeconds: 60})
			if tc.want == "uncertain_released" {
				requireSnapshotSuccess(t, err)
			} else if !errors.Is(err, store.ErrPoolBusy) {
				t.Fatalf("unverified runner should still hold the slot, got %v", err)
			}
		})
	}
}
