package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"whirlwind/internal/execution"
	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

// Startup owns the state lock and has already reaped its registered processes.
func (c config) releaseStoppedRunnerSlots(ctx context.Context, s *store.Store) error {
	data, err := filepath.EvalSymlinks(c.data)
	if err != nil {
		return err
	}
	rows, err := s.List(ctx, "budget_reservations")
	if err != nil {
		return err
	}
	for _, row := range rows {
		reservation, err := store.Decode[model.BudgetReservation](row)
		if err != nil {
			return err
		}
		if reservation.Status != "uncertain" || reservation.Pool == "" || reservation.AttemptID != row.ID || reservation.Owner == "" {
			continue
		}
		reason, err := stoppedRunnerReason(ctx, s, data, reservation)
		if err != nil {
			return err
		}
		if reason == "" {
			continue
		}
		changes, err := s.ReconciliationChanges(ctx, reservation.TaskID, row.ID, nil, nil)
		if err != nil {
			return err
		}
		changes = append(changes, store.Change{Kind: "audit", ID: store.ID(), Value: model.Audit{
			Task: reservation.TaskID, Source: "supervisor", Action: "budget_reconcile", Target: row.ID, Version: row.Version,
			Reason: reason,
		}})
		if err := s.Write(ctx, changes, nil); err != nil {
			return fmt.Errorf("release stopped runner slot %s: %w", row.ID, err)
		}
	}
	return nil
}

func stoppedRunnerReason(ctx context.Context, s *store.Store, data string, reservation model.BudgetReservation) (string, error) {
	id := reservation.AttemptID
	record, err := s.Get(ctx, "sessions", id)
	if errors.Is(err, store.ErrNotFound) {
		// Provider inference requires a saved session. Retain the reservation if
		// a runtime directory exists or its absence cannot be verified.
		if reservation.Kind != "" || reservation.Provider == "" || !localRunnerID(id) {
			return "", nil
		}
		_, err := os.Lstat(filepath.Join(data, "supervisor", "executions", id))
		if errors.Is(err, os.ErrNotExist) {
			return "Provider launch had no saved session or runtime during startup; unknown consumption retained", nil
		}
		return "", nil
	}
	if err != nil {
		return "", err
	}
	attempt, err := store.Decode[model.Attempt](record)
	if err != nil {
		return "", err
	}
	if reservation.Owner != attempt.Owner || reservation.TaskID != attempt.Task ||
		reservation.ProjectID != attempt.ProjectID || !stoppedNativeAttempt(data, id, attempt) {
		return "", nil
	}
	return "Verified native runner termination during startup; unknown consumption retained", nil
}

func localRunnerID(id string) bool {
	return filepath.IsLocal(id) && filepath.Base(id) == id && id != "."
}

func stoppedNativeAttempt(data, id string, attempt model.Attempt) bool {
	if !attempt.Finished || attempt.Status != "interrupted" || attempt.RuntimeKind != "nono" ||
		attempt.AttemptID != id || attempt.ExecutionID != id || attempt.ExecutionGeneration < 1 ||
		!localRunnerID(id) {
		return false
	}
	path := filepath.Join(data, "supervisor", "executions", id, "nono.json")
	if attempt.LifecycleFile != path {
		return false
	}
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil || canonical != path {
		return false
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	profile := execution.Profile{
		ExecutionID: id, ExecutionGeneration: attempt.ExecutionGeneration, DeadlineAt: attempt.DeadlineAt,
		ExecutionLabelValue: execution.OpenShellExecutionLabel(id, attempt.ExecutionGeneration),
		SandboxName:         execution.OpenShellSandboxName(id), LifecycleFile: path,
	}
	lifecycle, found, err := execution.ReadRuntimeLifecycle(profile)
	return err == nil && found && lifecycle.SandboxPhase == "Stopped" && lifecycle.SandboxHealth == "stopped" &&
		lifecycle.ActiveProcesses == 0 && lifecycle.SandboxID == "nono-"+profile.ExecutionLabelValue &&
		(attempt.SandboxID == "" || attempt.SandboxID == lifecycle.SandboxID)
}
