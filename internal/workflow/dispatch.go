package workflow

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"sort"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

// dispatch rotates projects durably and admits oldest work within capacity.
func (e *Engine) dispatch(ctx context.Context) {
	if e.settings(ctx).Stopped {
		return
	}
	e.dispatchProjectSetup(ctx)
	e.intakeApprovedIdeas(ctx)
	records, err := e.Store.List(ctx, "execution_plans")
	if err != nil {
		return
	}
	counts := e.runningCounts(records)
	projects, queues := dispatchQueues(records)
	cursor, err := e.loadDispatchCursor(ctx)
	if err != nil {
		return
	}
	e.dispatchProjectQueues(ctx, rotateDispatchProjects(projects, cursor.ProjectID), queues, counts, rotatedDispatchRoles(cursor.RoleQueue))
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

func (e *Engine) loadDispatchCursor(ctx context.Context) (dispatchCursor, error) {
	record, err := e.Store.Get(ctx, "dispatch_cursors", "execution_plans")
	if errors.Is(err, store.ErrNotFound) {
		return dispatchCursor{}, nil
	}
	if err != nil {
		return dispatchCursor{}, err
	}
	return store.Decode[dispatchCursor](record)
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

func (e *Engine) dispatchProjectQueues(ctx context.Context, projects []string, queues map[string][]model.ExecutionPlan, counts map[string]int, roles []string) {
	for {
		remaining := false
		for _, role := range roles {
			for _, project := range projects {
				queue := queues[project]
				index := slices.IndexFunc(queue, func(plan model.ExecutionPlan) bool { return roleQueue(plan.Stage) == role })
				if index < 0 {
					continue
				}
				remaining = true
				plan := queue[index]
				queues[project] = slices.Delete(queue, index, index+1)
				_, _ = e.dispatchTask(ctx, plan, counts, 0)
			}
		}
		if !remaining {
			return
		}
	}
}

type dispatchCursor struct {
	ProjectID string `json:"project_id"`
	RoleQueue string `json:"role_queue,omitempty"`
}

func runnableStage(stage string) bool {
	switch stage {
	case "waiting_quota", "plan_approval", "cancelled", "awaiting_selection", "paused", "questions", "approval", "pr_created", "complete", "error":
		return false
	}
	return true
}
func (e *Engine) runningCounts(records []model.Record) map[string]int {
	counts := map[string]int{}
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, record := range records {
		if _, running := e.running[record.ID]; running {
			task, _ := store.Decode[model.ExecutionPlan](record)
			counts[task.ProjectID]++
		}
	}
	return counts
}
func (e *Engine) dispatchTask(ctx context.Context, task model.ExecutionPlan, counts map[string]int, expected int) (bool, error) {
	if e.awaitingBundle(task.ID) {
		return false, ErrProjectSetup
	}
	project, err := e.dispatchProject(ctx, task.ProjectID)
	if err != nil {
		return false, err
	}
	limit := project.Policy.ProjectSlots
	if limit <= 0 {
		limit = e.settings(ctx).ProjectSlots
	}
	if counts[project.ID] >= limit {
		return false, nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.hasDispatchCapacity(ctx, task.ID) {
		return false, nil
	}
	if err := e.advanceDispatchCursor(ctx, task.ProjectID, roleQueue(task.Stage)); err != nil {
		return false, err
	}
	run, cancel := context.WithCancel(ctx)
	e.running[task.ID] = cancel
	counts[project.ID]++
	e.background.Go(func() {
		defer func() { e.mu.Lock(); delete(e.running, task.ID); e.mu.Unlock() }()
		err := e.runStepAtVersion(run, task.ID, expected, e.failOwnedStep)
		if isDiskFull(err) {
			e.diskFailure(err)
		}
		if expected == 0 && stepFailed(err) {
			e.fail(ctx, task.ID, err)
		}
	})
	return true, nil
}

func (e *Engine) dispatchProject(ctx context.Context, id string) (model.Project, error) {
	record, err := e.Store.Get(ctx, "projects", id)
	if err != nil {
		return model.Project{}, err
	}
	project, err := store.Decode[model.Project](record)
	if err == nil && project.Paused {
		return model.Project{}, ErrProjectPaused
	}
	if err == nil {
		err = e.checkProjectCheckout(ctx, project)
	}
	if err == nil && project.Status == "error" {
		err = ErrProjectSetup
	}
	return project, err
}

// hasDispatchCapacity is called with e.mu held.
func (e *Engine) hasDispatchCapacity(ctx context.Context, id string) bool {
	settings := e.settings(ctx)
	if e.closing || settings.Stopped {
		return false
	}
	_, busy := e.running[id]
	return !busy && len(e.running) < settings.GlobalSlots
}

func (e *Engine) advanceDispatchCursor(ctx context.Context, projectID, queue string) error {
	expected := 0
	if current, err := e.Store.Get(ctx, "dispatch_cursors", "execution_plans"); err == nil {
		expected = current.Version
	} else if !errors.Is(err, store.ErrNotFound) {
		return err
	}
	return e.Store.Put(ctx, "dispatch_cursors", "execution_plans", dispatchCursor{ProjectID: projectID, RoleQueue: queue}, expected)
}

func stepFailed(err error) bool {
	if err == nil || isDiskFull(err) || errors.Is(err, errDispatchBlocked) || errors.Is(err, context.Canceled) {
		return false
	}
	return !errors.Is(err, store.ErrLeased) && !errors.Is(err, store.ErrConflict) && !errors.Is(err, ErrProjectPaused) && !errors.Is(err, ErrProjectCheckout) && !errors.Is(err, ErrProjectSetup)
}
