package store

import (
	"database/sql"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"whirlwind/internal/model"
)

func TestListTDDChecksPreservesSamePlanVersionAndOrder(t *testing.T) {
	db, ctx := openTest(t), t.Context()
	type receipt struct {
		Plan    string `json:"plan_id"`
		Version int    `json:"plan_version"`
		Phase   string `json:"phase"`
	}
	fixture := []struct {
		id     string
		result receipt
	}{
		{"z-green", receipt{"target", 2, "green"}},
		{"b-wrong-plan", receipt{"other", 2, "green"}},
		{"y-wrong-version", receipt{"target", 1, "red"}},
		{"a-red", receipt{"target", 2, "red"}},
	}
	for _, row := range fixture {
		if err := db.Put(ctx, "tdd_checks", row.id, row.result, 0); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.DB.ExecContext(ctx, "UPDATE resources SET updated_at='tied' WHERE kind='tdd_checks'"); err != nil {
		t.Fatal(err)
	}
	rows, err := db.List(ctx, "tdd_checks")
	if err != nil {
		t.Fatal(err)
	}
	var want []model.Record
	for _, row := range rows {
		result, err := Decode[receipt](row)
		if err != nil {
			t.Fatal(err)
		}
		if result.Plan == "target" && result.Version == 2 {
			want = append(want, row)
		}
	}
	got, err := db.ListTDDChecks(ctx, "target", 2)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) || len(got) != 2 || got[0].ID != "a-red" {
		t.Fatalf("scoped rows don't match legacy lookup: got %v, want %v", got, want)
	}
}

func TestTDDLookupUpgradeSkipsMalformedHistoricalReceipt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	// Fixtures may have the accepted legacy columns without the modern JSON constraint.
	legacy := strings.ReplaceAll(currentSchema, " CHECK(json_valid(data))", "")
	if start := strings.Index(legacy, "CREATE INDEX IF NOT EXISTS tdd_checks_plan_version"); start >= 0 {
		legacy = legacy[:start] + legacy[start+strings.IndexByte(legacy[start:], ';')+1:]
	}
	_, err = raw.Exec(legacy + `
		INSERT INTO resources VALUES
			('tdd_checks','b-green',1,'{"plan_id":"target","plan_version":2}','same'),
			('tdd_checks','bad-old',1,'{invalid','same'),
			('tdd_checks','a-red',1,'{"plan_id":"target","plan_version":2}','same'),
			('tdd_checks','other-version',1,'{"plan_id":"target","plan_version":3}','same');`)
	closeErr := raw.Close()
	if err != nil || closeErr != nil {
		t.Fatalf("prepare legacy fixture: %v / %v", err, closeErr)
	}
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	got, err := db.ListTDDChecks(t.Context(), "target", 2)
	if err != nil || len(got) != 2 || got[0].ID != "a-red" || got[1].ID != "b-green" {
		t.Fatalf("valid historical receipts changed: %+v / %v", got, err)
	}
	if _, err := db.Get(t.Context(), "tdd_checks", "bad-old"); err != nil {
		t.Fatalf("historical data was removed: %v", err)
	}
	var id, parent, unused int
	var queryPlan string
	err = db.DB.QueryRowContext(t.Context(), "EXPLAIN QUERY PLAN "+listTDDChecksSQL, "target", 2).Scan(&id, &parent, &unused, &queryPlan)
	if err != nil || !strings.Contains(queryPlan, "tdd_checks_plan_version") {
		t.Fatalf("scoped reads must still use the receipt index: %q / %v", queryPlan, err)
	}
}

func BenchmarkTDDReceiptLookup(b *testing.B) {
	db, err := Open(filepath.Join(b.TempDir(), "state.db"))
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = db.Close() })
	ctx := b.Context()
	_, err = db.DB.ExecContext(ctx, `WITH RECURSIVE fixture(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM fixture WHERE n<20000)
INSERT INTO resources SELECT 'tdd_checks', printf('%05d',n), 1,
	json_object('plan_id',printf('plan-%d',(n-1)/10),'plan_version',2,'files',hex(zeroblob(2048))), 'same-time' FROM fixture`)
	if err != nil {
		b.Fatal(err)
	}
	type scope struct {
		Plan    string `json:"plan_id"`
		Version int    `json:"plan_version"`
	}
	b.Run("AllHistory", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			rows, err := db.List(ctx, "tdd_checks")
			if err != nil {
				b.Fatal(err)
			}
			matches := 0
			for _, row := range rows {
				r, err := Decode[scope](row)
				if err != nil {
					b.Fatal(err)
				}
				if r.Plan == "plan-1500" && r.Version == 2 {
					matches++
				}
			}
			if matches != 10 {
				b.Fatalf("found %d records", matches)
			}
		}
	})
	b.Run("MatchingPlan", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			rows, err := db.ListTDDChecks(ctx, "plan-1500", 2)
			if err != nil || len(rows) != 10 {
				b.Fatalf("found %d records: %v", len(rows), err)
			}
			for _, row := range rows {
				if _, err := Decode[scope](row); err != nil {
					b.Fatal(err)
				}
			}
		}
	})
}
