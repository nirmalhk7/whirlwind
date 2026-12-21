package workflow

import (
	"bytes"
	"slices"
	"sort"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

type projectDispatchQueues map[string][]model.ExecutionPlan

func (queues projectDispatchQueues) take(project, role string) (model.ExecutionPlan, bool) {
	queue := queues[project]
	index := slices.IndexFunc(queue, func(plan model.ExecutionPlan) bool { return roleQueue(plan.Stage) == role })
	if index < 0 {
		return model.ExecutionPlan{}, false
	}
	plan := queue[index]
	queues[project] = slices.Delete(queue, index, index+1)
	return plan, true
}

func dispatchQueues(records []model.Record) ([]string, map[string][]model.ExecutionPlan) {
	records = omitCompletedDispatchRecords(records)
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

func omitCompletedDispatchRecords(records []model.Record) []model.Record {
	for i, row := range records {
		if completedPlanRecord(row) {
			remaining := slices.Clone(records[:i])
			for _, row := range records[i+1:] {
				if !completedPlanRecord(row) {
					remaining = append(remaining, row)
				}
			}
			return remaining
		}
	}
	return records
}

// Probe the common persisted form before decoding just its stage. The marker
// alone is not proof: a nested or duplicate key can leave a plan runnable.
func completedPlanRecord(row model.Record) bool {
	if !bytes.Contains(row.Data, []byte(`"stage":"complete"`)) {
		return false
	}
	stage, err := store.Decode[struct {
		Stage string `json:"stage"`
	}](row)
	return err == nil && stage.Stage == "complete"
}

func rotateDispatchProjects(projects []string, last string) []string {
	index := sort.SearchStrings(projects, last)
	if index < len(projects) && projects[index] == last {
		index++
	}
	return append(append([]string{}, projects[index:]...), projects[:index]...)
}

func rotatedDispatchRoles(last string) []string {
	roles := []string{PlannerQueue, CodingQueue, ReviewerQueue, FinalizerQueue}
	next := slices.Index(roles, last) + 1
	return append(append(slices.Clone(roles[next:]), roles[:next]...), "")
}
