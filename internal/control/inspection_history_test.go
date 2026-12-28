package control

import (
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"whirlwind/internal/store"
)

func inspectionHistory(t testing.TB, count int) SupervisorDispatcher {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), inspectionFixtureDatabaseFile))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	tx, err := db.DB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	small, large := strings.Repeat("a", 512), strings.Repeat("b", 32<<10)
	for i := range count {
		body := small
		if i%10 == 0 {
			body = large
		}
		// Reverse the IDs so index order differs from inspection order.
		id := fmt.Sprintf("plan-%06d", count-i)
		data := fmt.Sprintf(`{"project_id":"p%d","stage":"complete","issue":{"body":%q}}`, i%7, body)
		if _, err := tx.Exec("INSERT INTO resources VALUES ('execution_plans',?,?,?,'same')", id, i+1, data); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return SupervisorDispatcher{DB: db.DB}
}

func TestInspectionHistoryPageParity(t *testing.T) {
	d := inspectionHistory(t, 257)
	ctx := t.Context()
	const kind = "execution_plans"
	for _, budget := range []int{0, maxInspectionPageBytes} {
		var cursor int64
		for {
			req := Request{ResourceID: kind, EventCursor: cursor, Limit: 100}
			got, err := d.readRecords(ctx, req, budget)
			if err != nil {
				t.Fatal(err)
			}
			rows, err := d.DB.QueryContext(ctx, "SELECT rowid,id,version,data,updated_at FROM resources WHERE kind=? AND rowid>? ORDER BY rowid LIMIT ?", kind, cursor, req.Limit+1)
			if err != nil {
				t.Fatal(err)
			}
			want := RecordPage{Kind: kind, Cursor: cursor}
			err = readInspectionPage(rows, &want, req.Limit, budget)
			if closeErr := rows.Close(); closeErr != nil {
				t.Fatal(closeErr)
			}
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("different page at cursor %d with budget %d: %v", cursor, budget, err)
			}
			if !got.HasMore {
				break
			}
			if got.NextCursor <= cursor {
				t.Fatal("cursor stalled")
			}
			cursor = got.NextCursor
		}
	}
}

func BenchmarkInspectionHistory(b *testing.B) {
	for _, n := range []int{0, 50, 10000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			d := inspectionHistory(b, n)
			for b.Loop() {
				snapshot, err := d.Snapshot(b.Context(), 100)
				if err != nil || len(snapshot["execution_plans"]) != n {
					b.Fatalf("incomplete snapshot: %v", err)
				}
			}
		})
	}
}

func TestInspectionIndexCoversAllInspectableKinds(t *testing.T) {
	d := inspectionHistory(t, 0)
	ctx := t.Context()
	if _, err := d.DB.ExecContext(ctx, "INSERT INTO resources VALUES('audit','seed',1,'{}','same')"); err != nil {
		t.Fatal(err)
	}
	for kind := range inspectableKinds {
		if _, err := d.DB.ExecContext(ctx, "INSERT INTO resources VALUES(?, 'fixture', 1, '{}', 'same')", kind); err != nil {
			t.Fatal(err)
		}
		for _, cursor := range []int64{0, 1} {
			page, err := d.records(ctx, Request{ResourceID: kind, EventCursor: cursor, Limit: 10})
			if err != nil || len(page.Records) != 1 || page.Records[0].ID != "fixture" {
				t.Fatalf("inspection for %s after %d lost its record: %+v %v", kind, cursor, page, err)
			}
		}
	}
}
