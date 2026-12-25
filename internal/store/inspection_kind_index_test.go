package store

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"

	"whirlwind/internal/model"
)

func TestInspectionKindIndexIsAddedOnlyOnWritableOpen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.DB.Exec("DROP INDEX resources_kind_rowid"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reader, err := OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	assertInspectionKindIndex(t, reader, 0)
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	writer, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writer.Close() })
	assertInspectionKindIndex(t, writer, 1)
}

func assertInspectionKindIndex(t *testing.T, db *Store, want int) {
	t.Helper()
	var count int
	err := db.DB.QueryRowContext(context.Background(), "SELECT count(*) FROM sqlite_master WHERE type='index' AND name='resources_kind_rowid'").Scan(&count)
	if err != nil || count != want {
		t.Fatalf("inspection kind indexes = %d, want %d: %v", count, want, err)
	}
}

func TestModeCancellationKeepsResourceEventOrder(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := t.Context()
	for _, kind := range []string{"questions", "permissions"} {
		for _, id := range []string{"z", "a"} {
			value := map[string]string{"status": "pending", "decision": "pending"}
			if err := db.Put(ctx, kind, id, value, 0); err != nil {
				t.Fatal(err)
			}
		}
	}
	var cursor int64
	if err := db.DB.QueryRow("SELECT max(id) FROM events").Scan(&cursor); err != nil {
		t.Fatal(err)
	}
	if err := db.ActivateMode(ctx, model.AgenticMode); err != nil {
		t.Fatal(err)
	}
	rows, err := db.DB.Query("SELECT kind,resource_id FROM events WHERE id>? ORDER BY id", cursor)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var kind, id string
		if err := rows.Scan(&kind, &id); err != nil {
			t.Fatal(err)
		}
		got = append(got, kind+":"+id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := []string{"permissions:a", "permissions:z", "questions:a", "questions:z", "workflow_config:global"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("cancellation event order = %v, want %v", got, want)
	}
}

func TestModeCancellationPreservesAnalyzedScanOrder(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := t.Context()
	for _, item := range []struct{ kind, id string }{
		{"questions", "z"}, {"permissions", "z"}, {"questions", "a"}, {"permissions", "a"},
	} {
		if err := db.Put(ctx, item.kind, item.id, map[string]string{"status": "pending", "decision": "pending"}, 0); err != nil {
			t.Fatal(err)
		}
	}
	var cursor int64
	if err := db.DB.QueryRow("SELECT max(id) FROM events").Scan(&cursor); err != nil {
		t.Fatal(err)
	}
	if _, err := db.DB.Exec("ANALYZE"); err != nil {
		t.Fatal(err)
	}
	if err := db.ActivateMode(ctx, model.AgenticMode); err != nil {
		t.Fatal(err)
	}
	rows, err := db.DB.Query("SELECT kind,resource_id FROM events WHERE id>? ORDER BY id", cursor)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var kind, id string
		if err := rows.Scan(&kind, &id); err != nil {
			t.Fatal(err)
		}
		got = append(got, kind+":"+id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := []string{"questions:z", "permissions:z", "questions:a", "permissions:a", "workflow_config:global"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("analyzed cancellation event order = %v, want %v", got, want)
	}
}
