package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func lastReviewByScan(ctx context.Context, s *Store, id string) ([]byte, error) {
	rows, err := s.List(ctx, "reviews")
	if err != nil {
		return nil, err
	}
	var found []byte
	for _, row := range rows {
		if strings.HasPrefix(row.ID, id+":") {
			found = row.Data
		}
	}
	if found == nil {
		return nil, sql.ErrNoRows
	}
	return found, nil
}

func TestLatestPlanReviewPreservesLegacySelection(t *testing.T) {
	s, ctx := openTest(t), t.Context()
	fixtures := []struct {
		id          any
		payload, at string
	}{
		{"plan_%:1:z", `{"old_version":true}`, "z"},
		{"plan_%:2:a", `{"one":1}`, "x"},
		{"plan_%:2:z", `{"two":2}`, "x"},
		{[]byte("plan_%:2:a"), `{"legacy_blob":true}`, "x"},
		{[]byte("plan_%:2:older"), `{"older":true}`, "w"},
		{"plan_%:20:z", `{"different_version":true}`, "z"},
		{"planAB:2:z", `{"different_plan":true}`, "z"},
		{"PLAN_%:2:z", `{"different_case":true}`, "z"},
		{"plan_%:2", `{"missing_separator":true}`, "z"},
	}
	for _, row := range fixtures {
		if _, err := s.DB.ExecContext(ctx, "INSERT INTO resources VALUES('reviews',?,1,?,?)", row.id, row.payload, row.at); err != nil {
			t.Fatal(err)
		}
	}
	for _, match := range []string{"plan_%:2", "plan_%:1", "plan_%:20", "missing", "PLAN_%:2"} {
		old, oldErr := lastReviewByScan(ctx, s, match)
		got, err := s.LatestPlanReview(ctx, match)
		if !errors.Is(err, oldErr) || !bytes.Equal(got, old) {
			t.Fatalf("%s: got %q (%v), want %q (%v)", match, got, err, old, oldErr)
		}
	}
	if payload, err := s.LatestPlanReview(ctx, "plan_%:2"); err != nil || !bytes.Equal(payload, []byte(`{"legacy_blob":true}`)) {
		t.Fatalf("timestamp ties should retain native SQLite ID order: %q (%v)", payload, err)
	}
	rows, err := s.DB.QueryContext(ctx, "EXPLAIN QUERY PLAN "+latestPlanReviewSQL, "x:", "x;", "x:", "x;")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	ranges := 0
	for rows.Next() {
		var a, b, c int
		var detail string
		if err := rows.Scan(&a, &b, &c, &detail); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(detail, "kind=? AND id>? AND id<?") {
			ranges++
		}
	}
	if err := rows.Err(); err != nil || ranges != 2 {
		t.Fatalf("expected two indexed prefix ranges, got %d (%v)", ranges, err)
	}
}

func BenchmarkLatestPlanReview(b *testing.B) {
	s, err := Open(":memory:")
	if err != nil {
		b.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	ctx := b.Context()
	tx, err := s.DB.Begin()
	if err != nil {
		b.Fatal(err)
	}
	payload := `{"evidence":"` + strings.Repeat("a", 4000) + `"}`
	for i := range 20_000 {
		plan := fmt.Sprintf("plan-%d:1", i%4000)
		id := fmt.Sprintf("%s:%d", plan, i)
		at := time.Unix(int64(i), 0).UTC().Format(time.RFC3339Nano)
		if _, err := tx.Exec("INSERT INTO resources VALUES('reviews',?,1,?,?)", id, payload, at); err != nil {
			b.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		b.Fatal(err)
	}
	b.Run("scan", func(b *testing.B) {
		for b.Loop() {
			if _, err := lastReviewByScan(ctx, s, "plan-1300:1"); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("range", func(b *testing.B) {
		for b.Loop() {
			if _, err := s.LatestPlanReview(ctx, "plan-1300:1"); err != nil {
				b.Fatal(err)
			}
		}
	})
}
