package store

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"whirlwind/internal/model"
)

func TestQuotaLookupMatchesLegacyPolling(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "state.db")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	legacy := strings.ReplaceAll(currentSchema, " CHECK(json_valid(data))", "")
	if start := strings.Index(legacy, "CREATE INDEX IF NOT EXISTS execution_plans_quota_wait"); start >= 0 {
		legacy = legacy[:start] + legacy[start+strings.IndexByte(legacy[start:], ';')+1:]
	}
	if _, err = raw.Exec(legacy); err != nil {
		t.Fatal(err)
	}
	fixtures := []struct {
		id   string
		data any
	}{
		{"canonical", `{"stage":"waiting_quota"}`},
		{"old-capital", `{"Stage":"waiting_quota"}`},
		{"escaped", `{"\u0073tage":"\u0077\u0061\u0069\u0074\u0069\u006E\u0067\u005F\u0071\u0075\u006f\u0074\u0061"}`},
		{"escaped-blob", []byte(`{"stage":"waiting\u005fquota"}`)},
		{"duplicate", `{"stage":"coding","stage":"waiting\u005Fquota"}`},
		{"last-wins", `{"stage":"waiting_quota","STAGE":"paused"}`},
		{"null", `{"stage":"waiting_quota","stage":null}`},
		{"type-mismatch", `{"stage":"waiting_quota","stage":12}`},
		{"malformed", `{invalid "waiting_quota"`},
		{"nested", `{"stage":"complete","details":{"stage":"waiting_quota"}}`},
		{"normal-history", `{"stage":"complete","notes":"install \u003ctool\u003e"}`},
	}
	for _, f := range fixtures {
		if _, err := raw.Exec("INSERT INTO resources VALUES ('execution_plans',?,3,?,'same')", f.id, f.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	all, err := s.List(ctx, "execution_plans")
	if err != nil {
		t.Fatal(err)
	}
	candidates, err := s.ListQuotaWaitCandidates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want, got := waitingPlanRecords(all), waitingPlanRecords(candidates)
	if !reflect.DeepEqual(want, got) || len(want) != 6 {
		t.Fatalf("eligible records differ: %v != %v", got, want)
	}
	for _, candidate := range candidates {
		if candidate.ID == "normal-history" {
			t.Fatal("normal HTML escaping defeats the index")
		}
	}
	if _, err := s.Get(ctx, "execution_plans", "malformed"); err != nil {
		t.Fatalf("opening retained history removed a record: %v", err)
	}
	var id, parent, unused int
	var queryPlan string
	err = s.DB.QueryRowContext(ctx, "EXPLAIN QUERY PLAN "+listQuotaWaitCandidatesSQL).Scan(&id, &parent, &unused, &queryPlan)
	if err != nil || !strings.Contains(queryPlan, "execution_plans_quota_wait") {
		t.Fatalf("quota lookup missed its index: %q / %v", queryPlan, err)
	}
}

func waitingPlanRecords(rows []model.Record) []model.Record {
	var matches []model.Record
	for _, row := range rows {
		task, err := Decode[model.ExecutionPlan](row)
		if err == nil && task.Stage == "waiting_quota" {
			matches = append(matches, row)
		}
	}
	return matches
}

func BenchmarkQuotaWaitLookup(b *testing.B) {
	s, err := Open(":memory:")
	if err != nil {
		b.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	tx, err := s.DB.Begin()
	if err != nil {
		b.Fatal(err)
	}
	ctx := b.Context()
	for i := range 20_000 {
		stage := "complete"
		if i%1000 == 0 {
			stage = "waiting_quota"
		}
		value := fmt.Sprintf(`{"stage":%q,"issue":{"body":%q}}`, stage, strings.Repeat("x", 4000))
		if _, err := tx.Exec("INSERT INTO resources VALUES ('execution_plans',?,1,?,'same')", fmt.Sprint(i), value); err != nil {
			b.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		b.Fatal(err)
	}
	b.Run("full", func(b *testing.B) {
		for b.Loop() {
			rows, err := s.List(ctx, "execution_plans")
			if err != nil || len(waitingPlanRecords(rows)) != 20 {
				b.Fatalf("baseline: %v", err)
			}
		}
	})
	b.Run("indexed", func(b *testing.B) {
		for b.Loop() {
			rows, err := s.ListQuotaWaitCandidates(ctx)
			if err != nil || len(waitingPlanRecords(rows)) != 20 {
				b.Fatalf("indexed: %v", err)
			}
		}
	})
}
