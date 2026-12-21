package workflow

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"testing"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

func TestLocalApprovalCandidatesMatchGoScanAfterReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "plans.sqlite")
	s, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	insertLocalApprovalScanFixtures(t, s)
	assertLocalApprovalScanParity(t, s)
	testApprovalScanTransitions(t, s)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	assertLocalApprovalScanParity(t, s)
}

func insertLocalApprovalScanFixtures(t *testing.T, s *store.Store) {
	t.Helper()
	ctx := t.Context()
	if _, err := s.DB.ExecContext(ctx, "PRAGMA ignore_check_constraints = ON"); err != nil {
		t.Fatal(err)
	}
	cases := []string{
		`{"id":"a","stage":"complete","issue":{"body":"legacy"}}`,
		`{"stage":"complete","stage":"coding"}`,
		`{"stage":"complete","Stage":"coding"}`,
		`{"stage":"complete","ſtage":"coding"}`,
		`{"stage":"complete","ſTAGE":"coding"}`,
		`{"stage":"complete","\u017ftage":"coding"}`,
		`{"stage":"complete","\u0053tage":"coding"}`,
		`{"stage":"complete","s\u0074age":"coding"}`,
		`{"stage":"coding","nested":{"stage":"complete"}}`,
		`{"stage":"coding","stage":"complete"}`,
		`{"stage":"complete","stage":null}`,
		`{"stage":"complete","stage":3}`,
		`{"stage":"complete","issue":"bad type"}`,
		`{"stage":"complete","project_id":"a","Project_ID":"b"}`,
		`{"stage":"complete","Stage\u0000":"coding"}`,
		`{"stage":"complete\u0000suffix","nested":{"stage":"complete"}}`,
		`{"stage":"complete","nested":{"stage":"coding"}}`,
		`{"Stage":"\u0063omplete","nested":{"stage":"complete"}}`,
		`{"stage":"complete","x":1e999}`,
		`{"stage":"complete","x":"\ud800"}`,
		`[{"stage":"complete"}]`,
		`{"stage":"complete"`,
		`{"stage":"complete"}` + "\x00junk",
		"null",
		"{}",
		`{"project_id":"x","stage":"new"}`,
		`{"stage":"complete","\u0073\u0074\u0061\u0067\u0065":"new"}`,
	}
	for i, input := range cases {
		for _, text := range []bool{false, true} {
			id := fmt.Sprintf("%03d-%t", i, text)
			var data any = []byte(input)
			if text {
				data = input
			}
			if _, err := s.DB.ExecContext(ctx, "INSERT INTO resources VALUES('execution_plans',?,1,?,'2026-01-01T00:00:00Z')", id, data); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := s.DB.ExecContext(ctx, "PRAGMA ignore_check_constraints = OFF"); err != nil {
		t.Fatal(err)
	}
}

func testApprovalScanTransitions(t *testing.T, s *store.Store) {
	t.Helper()
	ctx := t.Context()
	id := "transition"
	plan := model.ExecutionPlan{ID: id, ProjectID: "p", Stage: "coding"}
	requireWorkflowSuccess(t, s.Put(ctx, "execution_plans", id, plan, 0))
	assertLocalApprovalScanParity(t, s)

	abort := errors.New("interrupted transition")
	err := s.Transaction(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM resources WHERE kind='execution_plans' AND id=?", id); err != nil {
			return err
		}
		return abort
	})
	if !errors.Is(err, abort) {
		t.Fatalf("interrupted write: %v", err)
	}
	assertLocalApprovalScanParity(t, s)

	plan.Stage = "complete"
	requireWorkflowSuccess(t, s.Put(ctx, "execution_plans", id, plan, 1))
	assertLocalApprovalScanParity(t, s)
}

func localApprovalRowsAfterCompletionFilter(rows []model.Record) []model.Record {
	var result []model.Record
	for _, r := range rows {
		if !completedPlanRecord(r) {
			result = append(result, r)
		}
	}
	return result
}

func assertLocalApprovalScanParity(t *testing.T, s *store.Store) {
	t.Helper()
	ctx := t.Context()
	before, err := s.List(ctx, "execution_plans")
	if err != nil {
		t.Fatal(err)
	}
	after, err := s.ListLocalApprovalCandidates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) >= len(before) {
		t.Fatal("the scan did not omit completed history")
	}
	expected, actual := localApprovalRowsAfterCompletionFilter(before), localApprovalRowsAfterCompletionFilter(after)
	if !slices.EqualFunc(expected, actual, func(a, b model.Record) bool {
		return a.ID == b.ID && a.Version == b.Version && a.CreatedOrder == b.CreatedOrder &&
			a.UpdatedAt == b.UpdatedAt && slices.Equal(a.Data, b.Data)
	}) {
		t.Fatalf("got candidate IDs %v, want %v", localApprovalScanIDs(actual), localApprovalScanIDs(expected))
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s.ListLocalApprovalCandidates(cancelled); err != context.Canceled {
		t.Fatalf("cancelled read: %v", err)
	}
}

func localApprovalScanIDs(rows []model.Record) []string {
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	return ids
}
