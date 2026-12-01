package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

func TestStateBackupRestoreCommittedWAL(t *testing.T) {
	ctx := t.Context()
	parent, source, active := openBackupFixture(t)
	backup, restored := filepath.Join(parent, "backup"), filepath.Join(parent, "restored")
	_, err := active.DB.Exec("PRAGMA wal_autocheckpoint=0")
	requireSnapshotSuccess(t, err)

	plan := model.ExecutionPlan{
		ID: "paused", PlanVersion: 2, Stage: "paused", Approved: true,
		Wait: &model.ExecutionPlanWait{Kind: "quota", ResumeStage: "coding", PlanVersion: 2},
		Plan: &model.PlanSpecification{Scope: []string{"README.md"}, Approval: &model.PlanApproval{PlanVersion: 2, DocumentHash: "approved-document"}},
	}
	reservation := model.BudgetReservation{AttemptID: "attempt", TaskID: plan.ID, Status: "uncertain", Tokens: 120}
	requireSnapshotSuccess(t, active.Put(ctx, "execution_plans", plan.ID, plan, 0))
	requireSnapshotSuccess(t, active.Put(ctx, "budget_reservations", reservation.AttemptID, reservation, 0))
	requireSnapshotSuccess(t, active.Put(ctx, "sessions", "attempt", model.Attempt{AttemptID: "attempt", Task: plan.ID, SandboxID: "inert-runtime", Finished: true}, 0))
	artifact, err := active.Capture(ctx, "attempt", "tool", "text/plain", []byte("inert evidence"), 80, false)
	requireSnapshotSuccess(t, err)

	paths := []string{"settings.yaml", ".env", "auth.json", "external-plan.md"}
	for _, name := range paths {
		requireSnapshotSuccess(t, os.WriteFile(filepath.Join(source, name), []byte("inert credential or file sentinel"), 0600))
	}
	wal, err := os.Stat(filepath.Join(source, stateDatabase+"-wal"))
	requireSnapshotSuccess(t, err)
	if wal.Size() == 0 {
		t.Fatal("fixture has no committed WAL frames")
	}
	// An open writer has modified the same task, but its update is uncommitted.
	tx, err := active.DB.BeginTx(ctx, nil)
	requireSnapshotSuccess(t, err)
	defer func() { _ = tx.Rollback() }()
	_, err = tx.Exec("UPDATE resources SET data=json_set(data,'$.stage','uncommitted') WHERE kind='execution_plans' AND id=?", plan.ID)
	requireSnapshotSuccess(t, err)

	requireSnapshotSuccess(t, runStateCommand(ctx, []string{"backup", source, backup}))
	requireSnapshotSuccess(t, runStateCommand(ctx, []string{"restore", backup, restored}))
	assertSnapshotNames(t, backup, []string{inspectionOnlyMarker, snapshotManifest, snapshotParityMarker, stateDatabase})
	assertSnapshotNames(t, restored, []string{inspectionOnlyMarker, snapshotParityMarker, stateDatabase})
	requireSnapshotSuccess(t, tx.Commit())

	reader, err := store.OpenReadOnly(filepath.Join(restored, stateDatabase))
	requireSnapshotSuccess(t, err)
	t.Cleanup(func() { _ = reader.Close() })
	got := readSnapshotRecord[model.ExecutionPlan](t, reader, "execution_plans", plan.ID)
	if !reflect.DeepEqual(got, plan) {
		t.Errorf("restored task changed: %+v", got)
	}
	if got := readSnapshotRecord[model.BudgetReservation](t, reader, "budget_reservations", reservation.AttemptID); got != reservation {
		t.Errorf("restored budget changed: %+v", got)
	}
	if got := readSnapshotRecord[model.Attempt](t, reader, "sessions", "attempt"); got.SandboxID != "inert-runtime" {
		t.Errorf("runtime identity lost: %+v", got)
	}
	_, blob, err := reader.Artifact(ctx, artifact.ID)
	requireSnapshotSuccess(t, err)
	if !bytes.Equal(blob, []byte("inert evidence")) {
		t.Errorf("restored evidence: %q", blob)
	}
	if got := readSnapshotRecord[model.ExecutionPlan](t, active, "execution_plans", plan.ID); got.Stage != "uncommitted" {
		t.Errorf("backup disturbed source writer: %s", got.Stage)
	}
	for _, data := range []string{backup, restored} {
		_, _, err := (config{data: data}).openState()
		if err == nil || !strings.Contains(err.Error(), "external recovery files were not captured") {
			t.Errorf("supervisor startup from %s: %v", data, err)
		}
	}
}

func TestStateRestoreRejectsIncompleteOrCorruptBundle(t *testing.T) {
	parent, source, _ := openBackupFixture(t)
	backup := filepath.Join(parent, "backup")
	ctx := t.Context()
	requireSnapshotSuccess(t, runStateCommand(ctx, []string{"backup", source, backup}))
	database := filepath.Join(backup, stateDatabase)
	manifest := filepath.Join(backup, snapshotManifest)
	original, err := os.ReadFile(database)
	requireSnapshotSuccess(t, err)
	originalManifest, err := os.ReadFile(manifest)
	requireSnapshotSuccess(t, err)

	mutations := []struct {
		name, diagnostic string
		alter            func()
	}{
		{"missing manifest", snapshotManifest, func() { requireSnapshotSuccess(t, os.Remove(manifest)) }},
		{"missing parity identity", snapshotParityMarker, func() {
			requireSnapshotSuccess(t, os.Remove(filepath.Join(backup, snapshotParityMarker)))
		}},
		{"missing database", stateDatabase, func() { requireSnapshotSuccess(t, os.Remove(database)) }},
		{"corrupt database", "checksum mismatch", func() {
			requireSnapshotSuccess(t, os.WriteFile(database, []byte("inert corrupt bytes"), 0600))
		}},
		{"invalid SQLite with matching checksum", "open SQLite snapshot", func() {
			body := []byte("inert invalid SQLite bytes")
			requireSnapshotSuccess(t, os.WriteFile(database, body, 0600))
			requireSnapshotSuccess(t, os.WriteFile(manifest, []byte(fmt.Sprintf("%s%x\n", snapshotFormat, sha256.Sum256(body))), 0600))
		}},
		{"symlink database", stateDatabase, func() {
			requireSnapshotSuccess(t, os.Remove(database))
			requireSnapshotSuccess(t, os.Symlink(filepath.Join(source, stateDatabase), database))
		}},
	}
	for _, check := range mutations {
		t.Run(check.name, func(t *testing.T) {
			check.alter()
			destination := filepath.Join(parent, "restored")
			err := runStateCommand(ctx, []string{"restore", backup, destination})
			if err == nil || !strings.Contains(err.Error(), check.diagnostic) {
				t.Errorf("restore error = %v, want %q", err, check.diagnostic)
			}
			assertSnapshotAbsent(t, destination)
			if err := os.Remove(database); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			requireSnapshotSuccess(t, os.WriteFile(database, original, 0600))
			requireSnapshotSuccess(t, os.WriteFile(manifest, originalManifest, 0600))
			requireSnapshotSuccess(t, os.WriteFile(filepath.Join(backup, snapshotParityMarker), []byte(parityStateIdentity), 0600))
		})
	}
}

func TestStateSnapshotDestinationIsExclusiveAndUnpublishedAfterFailure(t *testing.T) {
	parent, source, _ := openBackupFixture(t)
	destination := filepath.Join(parent, "destination")
	ctx := t.Context()
	interrupted := errors.New("inert interruption")
	err := writeStateDirectory(ctx, source, destination, func(stage string) error {
		assertSnapshotAbsent(t, destination)
		requireSnapshotSuccess(t, writeSnapshotFile(stage, stateDatabase, "incomplete"))
		return interrupted
	})
	if !errors.Is(err, interrupted) {
		t.Fatalf("interruption error = %v", err)
	}
	assertSnapshotAbsent(t, destination)
	assertSnapshotNames(t, parent, []string{"source"})

	ctx, cancel := context.WithCancel(ctx)
	err = writeStateDirectory(ctx, source, destination, func(stage string) error {
		requireSnapshotSuccess(t, writeSnapshotFile(stage, stateDatabase, "inert state"))
		cancel()
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation error = %v", err)
	}
	assertSnapshotAbsent(t, destination)

	err = writeStateDirectory(t.Context(), source, destination, func(stage string) error {
		requireSnapshotSuccess(t, writeSnapshotFile(stage, stateDatabase, "inert state"))
		return os.Mkdir(destination, 0755)
	})
	if !errors.Is(err, os.ErrExist) {
		t.Fatalf("racing destination error = %v", err)
	}
	assertSnapshotNames(t, destination, nil)

	nested := filepath.Join(source, "nested")
	err = runStateCommand(t.Context(), []string{"backup", source, nested})
	if err == nil || !strings.Contains(err.Error(), "outside the source") {
		t.Fatalf("nested destination error = %v", err)
	}
	assertSnapshotAbsent(t, nested)
}

func openBackupFixture(t *testing.T) (string, string, *store.Store) {
	t.Helper()
	parent := t.TempDir()
	source := filepath.Join(parent, "source")
	requireSnapshotSuccess(t, os.Mkdir(source, 0700))
	requireSnapshotSuccess(t, prepareFreshState(source))
	s, err := store.Open(filepath.Join(source, stateDatabase))
	requireSnapshotSuccess(t, err)
	t.Cleanup(func() { _ = s.Close() })
	return parent, source, s
}

func readSnapshotRecord[T any](t *testing.T, s *store.Store, kind, id string) T {
	t.Helper()
	record, err := s.Get(t.Context(), kind, id)
	requireSnapshotSuccess(t, err)
	value, err := store.Decode[T](record)
	requireSnapshotSuccess(t, err)
	return value
}

func assertSnapshotNames(t *testing.T, directory string, expected []string) {
	t.Helper()
	entries, err := os.ReadDir(directory)
	requireSnapshotSuccess(t, err)
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	if !reflect.DeepEqual(names, expected) {
		t.Errorf("directory %s contains %v, want %v", directory, names, expected)
	}
}

func assertSnapshotAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Errorf("expected no destination at %s, got %v", path, err)
	}
}

func requireSnapshotSuccess(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
