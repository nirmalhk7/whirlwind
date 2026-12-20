package store

import (
	"path/filepath"
	"reflect"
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
