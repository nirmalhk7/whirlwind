package workflow

import (
	"encoding/json"
	"maps"
	"slices"
	"testing"

	"whirlwind/internal/model"
)

func TestRoleDispatchRotatesAfterPersistedRole(t *testing.T) {
	want := []string{ReviewerQueue, FinalizerQueue, PlannerQueue, CodingQueue, ""}
	if got := rotatedDispatchRoles(CodingQueue); !slices.Equal(got, want) {
		t.Fatalf("dispatch roles=%v, want %v", got, want)
	}
	first := model.Record{CreatedOrder: 10, UpdatedAt: "2026-11-01T07:00:00Z"}
	second := model.Record{CreatedOrder: 2, UpdatedAt: "2026-11-01T07:00:00.01Z"}
	if !roleQueueRowBefore(first, second) || roleQueueRowBefore(second, first) {
		t.Fatal("FIFO order followed original plan creation instead of revision time")
	}
}

func TestDispatchQueuesGroupCurrentRevisionInFIFOOrder(t *testing.T) {
	row := func(id, project, stage, at string) model.Record {
		plan := model.ExecutionPlan{ID: id, ProjectID: project, Stage: stage}
		data, err := json.Marshal(plan)
		if err != nil {
			t.Fatal(err)
		}
		return model.Record{ID: id, Data: data, UpdatedAt: "2026-11-01T07:" + at + "Z"}
	}
	projects, queues := dispatchQueues([]model.Record{
		row("repair-new", "alpha", "repair", "00:04"),
		row("review", "beta", "review", "00:03"),
		row("finished", "gamma", "complete", "00:01"),
		row("legacy", "alpha", "legacy-stage", "00:06"),
		row("code-old", "alpha", "coding", "00:02"),
	})
	if !slices.Equal(projects, []string{"alpha", "beta"}) {
		t.Fatalf("dispatch projects = %v", projects)
	}
	want := map[dispatchQueueKey][]string{
		{CodingQueue, "alpha"}:  {"code-old", "repair-new"},
		{ReviewerQueue, "beta"}: {"review"},
		{"", "alpha"}:           {"legacy"},
	}
	got := map[dispatchQueueKey][]string{}
	for key, queue := range queues {
		for _, plan := range queue {
			got[key] = append(got[key], plan.ID)
		}
	}
	if !maps.EqualFunc(got, want, slices.Equal[[]string]) {
		t.Fatalf("dispatch queues = %v, want %v", got, want)
	}
}
