package workflow

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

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
