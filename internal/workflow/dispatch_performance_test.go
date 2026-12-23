package workflow

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

func TestDispatchCandidatesPreserveQueuesAndRunningSlots(t *testing.T) {
	for _, encoding := range []string{"UTF-8", "UTF-16le"} {
		t.Run(encoding, func(t *testing.T) {
			path := store.StateDatabasePath(t.TempDir())
			db, err := sql.Open("sqlite", path)
			requireWorkflowSuccess(t, err)
			_, err = db.Exec("PRAGMA encoding = '" + encoding + "'; CREATE TABLE initialize (id); DROP TABLE initialize")
			requireWorkflowSuccess(t, err)
			requireWorkflowSuccess(t, db.Close())
			s, err := store.Open(path)
			requireWorkflowSuccess(t, err)
			defer s.Close()
			var actual string
			requireWorkflowSuccess(t, s.DB.QueryRow("PRAGMA encoding").Scan(&actual))
			if actual != encoding {
				t.Fatalf("database encoding %s, want %s", actual, encoding)
			}
			insertLocalApprovalScanFixtures(t, s)
			assertLocalApprovalScanParity(t, s)
			assertDispatchCandidateParity(t, s)
		})
	}
}

func assertDispatchCandidateParity(t *testing.T, s *store.Store) {
	t.Helper()
	ctx := t.Context()
	const runningID = "completed-running-α"
	for _, id := range []any{runningID, []byte(runningID)} {
		_, err := s.DB.ExecContext(ctx, "INSERT INTO resources VALUES('execution_plans',?,1,?,'same')",
			id, `{"stage":"complete","project_id":"running-project"}`)
		requireWorkflowSuccess(t, err)
	}
	all, err := s.List(ctx, "execution_plans")
	requireWorkflowSuccess(t, err)
	e := Engine{Store: s, running: map[string]context.CancelFunc{runningID: func() {}}}
	candidates, err := s.ListDispatchCandidates(ctx, e.dispatchRunningIDs())
	requireWorkflowSuccess(t, err)
	if len(candidates) >= len(all) {
		t.Fatal("dispatch retained all completed history")
	}
	wantProjects, wantQueues := dispatchQueues(all)
	gotProjects, gotQueues := dispatchQueues(candidates)
	if !reflect.DeepEqual(wantProjects, gotProjects) || !reflect.DeepEqual(wantQueues, gotQueues) {
		t.Fatal("dispatch candidates changed runnable plans or their order")
	}
	want := e.runningCounts(all)
	if got := e.runningCounts(candidates); !reflect.DeepEqual(want, got) || got["running-project"] != 2 {
		t.Fatalf("running slot counts %v, want %v", got, want)
	}
	delete(e.running, runningID)
	candidates, err = s.ListDispatchCandidates(ctx, e.dispatchRunningIDs())
	requireWorkflowSuccess(t, err)
	for _, row := range candidates {
		if row.ID == runningID {
			t.Fatal("completed plan still appeared after the worker released its slot")
		}
	}

	_, err = s.DB.ExecContext(ctx, "INSERT INTO resources VALUES('execution_plans','bad-version','invalid',?,'same')",
		`{"stage":"complete"}`)
	requireWorkflowSuccess(t, err)
	_, beforeErr := s.List(ctx, "execution_plans")
	_, afterErr := s.ListDispatchCandidates(ctx, nil)
	if beforeErr == nil || afterErr == nil {
		t.Fatalf("expected both scans to report unreadable metadata, got %v and %v", beforeErr, afterErr)
	}
}

func dispatchBeforeFiltering(records []model.Record) ([]string, map[string][]model.ExecutionPlan) {
	sort.SliceStable(records, func(i, j int) bool { return roleQueueRowBefore(records[i], records[j]) })
	queues := map[string][]model.ExecutionPlan{}
	var projects []string
	for _, record := range records {
		plan, err := store.Decode[model.ExecutionPlan](record)
		if err == nil && runnableStage(plan.Stage) {
			if _, found := queues[plan.ProjectID]; !found {
				projects = append(projects, plan.ProjectID)
			}
			queues[plan.ProjectID] = append(queues[plan.ProjectID], plan)
		}
	}
	sort.Strings(projects)
	return projects, queues
}

func TestDispatchFilteringPreservesOrderAndRunningCapacity(t *testing.T) {
	input := []struct{ project, stage, timestamp string }{
		{"p1", "coding", "2026-12-20T08:00:00Z"},
		{"p1", "planning", "2026-12-20T07:00:00Z"},
		{"p1", "reviewing", "2026-12-20T08:00:00.1Z"},
		{"p1", "coding", "2026-12-20T03:00:00-05:00"},
		{"p1", "coding", "invalid"},
		{"p1", "complete", "2026-12-20T06:00:00Z"},
		{"p2", "coding", "2026-12-20T08:00:00Z"},
		{"p2", "waiting_quota", "2026-12-20T07:00:00Z"},
		{"p2", "unfamiliar_stage", "2026-12-20T08:00:00Z"},
	}
	var rows []model.Record
	for i, f := range input {
		id := fmt.Sprint(i)
		rows = append(rows, model.Record{
			ID: id, UpdatedAt: f.timestamp, CreatedOrder: int64(len(input) - i),
			Data: []byte(fmt.Sprintf(`{"id":%q,"project_id":%q,"stage":%q}`, id, f.project, f.stage)),
		})
	}
	rows = append(rows,
		model.Record{ID: "invalid-json", Data: []byte("{")},
		model.Record{Data: []byte(`{"id":"duplicate","project_id":"p2","stage":"complete","Stage":"coding"}`)},
		model.Record{Data: []byte(`{"id":"nested","project_id":"p2","stage":"coding","nested":{"stage":"complete"}}`)},
		model.Record{Data: []byte(`{"id":"legacy","project_id":"p2","Stage":"complete"}`)},
		model.Record{Data: []byte(`{"id":"invalid-body","project_id":"p2","stage":"coding","score":"wrong type"}`)},
	)
	oldProjects, oldQueues := dispatchBeforeFiltering(slices.Clone(rows))
	projects, queues := dispatchQueues(rows)
	if !reflect.DeepEqual(oldProjects, projects) || !reflect.DeepEqual(oldQueues, queues) {
		t.Fatal("filtering altered the projects or ordered plans")
	}
	// A plan can already be complete while its worker is still releasing its slot.
	e := Engine{running: map[string]context.CancelFunc{"5": func() {}}}
	if got := e.runningCounts(rows); got["p1"] != 1 {
		t.Fatalf("completed plan still owned by a worker was not counted: %v", got)
	}
}

func BenchmarkDispatchQueueHistory(b *testing.B) {
	body := strings.Repeat("x", 4000)
	for _, scenario := range []string{"mostly_completed", "all_runnable"} {
		b.Run(scenario, func(b *testing.B) {
			rows := make([]model.Record, 20_000)
			for i := range rows {
				stage := "coding"
				if scenario == "mostly_completed" && i%1000 != 0 {
					stage = "complete"
				}
				rows[i] = model.Record{
					ID: fmt.Sprint(i), UpdatedAt: "2026-12-20T08:00:00Z", CreatedOrder: int64(i),
					Data: []byte(fmt.Sprintf(`{"project_id":"p%d","stage":%q,"issue":{"body":%q}}`, i%7, stage, body)),
				}
			}
			b.Run("full_sort", func(b *testing.B) {
				for b.Loop() {
					dispatchBeforeFiltering(slices.Clone(rows))
				}
			})
			b.Run("runnable_sort", func(b *testing.B) {
				for b.Loop() {
					dispatchQueues(rows)
				}
			})
		})
	}
}

func BenchmarkSupervisorPlanScan(b *testing.B) {
	for _, fixture := range []struct {
		name                   string
		count, completePercent int
	}{{"normal", 80, 90}, {"history", 10000, 99}, {"active", 80, 0}} {
		b.Run(fixture.name, func(b *testing.B) {
			ctx := b.Context()
			s, err := store.Open(store.StateDatabasePath(filepath.Join(b.TempDir(), "state")))
			if err != nil {
				b.Fatal(err)
			}
			defer s.Close()
			body := strings.Repeat("Synthetic backlog issue body. It also includes \"markup\" and a newline.\n", 75)
			for i := range fixture.count {
				stage := "complete"
				if i%100 < 100-fixture.completePercent {
					stage = "plan_approval"
				}
				id := fmt.Sprintf("audit-%06d", i)
				task := model.ExecutionPlan{ID: id, ProjectID: fmt.Sprintf("audit-project-%d", i%10), Stage: stage, Issue: model.Issue{Body: body}}
				if err := s.Put(ctx, "execution_plans", id, task, 0); err != nil {
					b.Fatal(err)
				}
			}
			engine := New(s, nil, "")
			if fixture.count > 0 {
				engine.running["audit-000001"] = func() {}
			}
			b.ResetTimer()
			for b.Loop() {
				engine.refreshLocalApprovals(ctx)
				engine.dispatch(ctx)
			}
		})
	}
}
