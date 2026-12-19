package dashboard

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"whirlwind/internal/control"
	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

func TestReadTaskRecoveryFindsCurrentAndLegacyState(t *testing.T) {
	for _, tc := range []struct {
		name        string
		indexValue  string
		legacyValue string
		want        string
	}{
		{name: "current index", indexValue: "index database", want: "index database"},
		{name: "legacy database", legacyValue: "legacy database", want: "legacy database"},
		{name: "current preferred", indexValue: "index database", legacyValue: "legacy database", want: "index database"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			directory := t.TempDir()
			if tc.indexValue != "" {
				seedRecoveryDatabase(t, filepath.Join(directory, store.StateDatabaseName), tc.indexValue)
			}
			if tc.legacyValue != "" {
				seedRecoveryDatabase(t, filepath.Join(directory, store.LegacyStateDatabaseName), tc.legacyValue)
			}
			recovery, err := New(directory).readTaskRecovery(context.Background(), "recovery-plan", false)
			if err != nil {
				t.Fatal(err)
			}
			if recovery.Blocker != tc.want {
				t.Fatalf("recovery blocker = %q, want %q", recovery.Blocker, tc.want)
			}
		})
	}
}

func TestReadTaskRecoveryMissingStateDoesNotCreateDatabase(t *testing.T) {
	directory := t.TempDir()
	if _, err := New(directory).readTaskRecovery(context.Background(), "missing", false); err == nil {
		t.Fatal("missing recovery state unexpectedly opened")
	}
	for _, name := range []string{store.StateDatabaseName, store.LegacyStateDatabaseName} {
		if _, err := os.Stat(filepath.Join(directory, name)); !os.IsNotExist(err) {
			t.Fatalf("read-only recovery inspection created %s: %v", name, err)
		}
	}
}

func TestReadTaskRecoveryUsesOnlineSupervisorCommand(t *testing.T) {
	want := model.TaskRecovery{PlanID: "recovery-plan", RecordVersion: 9, PlanVersion: 4, Blocker: "live supervisor"}
	calls := 0
	d := New(t.TempDir())
	d.commands = func(_ context.Context, request control.Request) (json.RawMessage, error) {
		calls++
		if request.Operation != control.TaskRecoveryOperation || request.PlanID != want.PlanID {
			t.Fatalf("online recovery request = %+v", request)
		}
		return json.Marshal(want)
	}
	got, err := d.readTaskRecovery(context.Background(), want.PlanID, true)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 || got != want {
		t.Fatalf("online recovery = %+v after %d commands, want %+v", got, calls, want)
	}
}

func seedRecoveryDatabase(t *testing.T, path, blocker string) {
	t.Helper()
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	task := model.ExecutionPlan{
		ID: "recovery-plan", ProjectID: "project", PlanVersion: 4, Stage: "waiting_quota",
		Wait: &model.ExecutionPlanWait{Kind: "quota", Reason: blocker, PlanVersion: 4},
	}
	if err := db.Put(context.Background(), "execution_plans", task.ID, task, 0); err != nil {
		t.Fatal(err)
	}
}
