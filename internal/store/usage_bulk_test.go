package store

import (
	"database/sql"
	"path/filepath"
	"testing"

	"whirlwind/internal/model"
)

func TestBulkUsageReadsPinnedLedgerSnapshot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	reader, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	writer, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	ctx := t.Context()
	err = reader.Transaction(ctx, func(tx *sql.Tx) error {
		var rows int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM resources").Scan(&rows); err != nil {
			return err
		}
		if err := writer.Write(ctx, []Change{
			{Kind: "usage", ID: "a", Value: model.UsageEntry{TaskID: "p", AttemptID: "a"}},
			{Kind: "budget_reservations", ID: "a", Value: model.BudgetReservation{TaskID: "p", AttemptID: "a", Status: "complete"}},
			{Kind: "sessions", ID: "b", Value: model.Attempt{Task: "p"}},
		}, nil); err != nil {
			return err
		}
		got, err := taskUsageReportsTx(ctx, tx, []string{"p"})
		if err != nil {
			return err
		}
		if got["p"].Attempts != 0 || len(got["p"].Entries) != 0 {
			t.Errorf("snapshot saw concurrent writes: %+v", got["p"])
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := reader.TaskUsageReports(ctx, []string{"p"})
	if err != nil {
		t.Fatal(err)
	}
	if got["p"].Attempts != 2 || len(got["p"].Entries) != 2 {
		t.Fatalf("new snapshot lost writes: %+v", got["p"])
	}
}

func TestBulkUsageRetainsMalformedLedgerErrors(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.DB.Exec(`INSERT INTO resources VALUES ('usage','broken',1,'{"plan_id":"other","attempt_id":[]}','same')`); err != nil {
		t.Fatal(err)
	}
	_, individual := db.TaskUsage(t.Context(), "requested")
	_, grouped := db.TaskUsageReports(t.Context(), []string{"requested"})
	if individual == nil || grouped == nil || individual.Error() != grouped.Error() {
		t.Fatalf("malformed ledger error mismatch: %v versus %v", individual, grouped)
	}
}
