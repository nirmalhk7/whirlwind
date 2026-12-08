package workflow

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

func TestRoleQueueHeadPreservesLegacyOrderAndEligibility(t *testing.T) {
	engine := queueHeadFixture(t)
	ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	for _, row := range []struct{ id, at, data string }{
		{"complete", "legacy-0", `{"id":"complete","project_id":"fixture","stage":"complete","error":"planning","selection":{"candidate_id":"idea","selected_at":"now"}}`},
		{"unselected", "legacy-1", `{"id":"unselected","project_id":"fixture","stage":"planning"}`},
		{"valid", "2026-01-01T00:00:00Z", `{"id":"valid","project_id":"fixture","stage":"planning","selection":{"candidate_id":"idea","selected_at":"now"}}`},
		{"first-legacy", "legacy-z", `{"id":"first-legacy","project_id":"fixture","stage":"complete","STAGE":"plann\u0069ng","selection":{"candidate_id":"idea","selected_at":"now"}}`},
		{"second-legacy", "legacy-a", `{"id":"second-legacy","project_id":"fixture","stage":"plan_ready","selection":{"candidate_id":"idea","selected_at":"now"}}`},
	} {
		_, err := engine.Store.DB.ExecContext(ctx, "INSERT INTO resources (kind,id,version,data,updated_at) VALUES ('execution_plans',?,1,?,?)", row.id, row.data, row.at)
		requireWorkflowSuccess(t, err)
	}
	requireWorkflowSuccess(t, engine.Store.Put(ctx, "settings", "global", Settings{Stopped: true}, 0))
	run, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		engine.Run(run)
	}()
	defer func() { cancel(); <-done }()

	got, err := engine.RequestRoleQueue(ctx, "pop", RoleWork{Queue: PlannerQueue})
	want := RoleQueueAdmission{RoleWork: RoleWork{Queue: PlannerQueue, ProjectID: "fixture", PlanID: "first-legacy", Version: 1}, Status: "waiting"}
	if err != nil || got != want {
		t.Fatalf("empty pop = %+v, %v, want %+v", got, err, want)
	}
	for _, work := range []RoleWork{
		{Queue: PlannerQueue, ProjectID: "other", PlanID: "first-legacy", Version: 1},
		{Queue: PlannerQueue, ProjectID: "fixture", PlanID: "first-legacy", Version: 2},
	} {
		if _, err := engine.RequestRoleQueue(ctx, "pop", work); !errors.Is(err, store.ErrConflict) {
			t.Fatalf("named pop for %+v = %v, want version conflict", work, err)
		}
	}
}

func TestRoleQueueHeadRequiresCurrentLocalApproval(t *testing.T) {
	engine, plan := localPlanFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	plan, version := localStoredTask(t, engine, plan.ID)
	plan.Stage = "coding"
	requireWorkflowSuccess(t, engine.Store.Put(ctx, "execution_plans", plan.ID, plan, version))

	_, err := engine.RequestRoleQueue(ctx, "pop", RoleWork{Queue: CodingQueue})
	if err == nil || err.Error() != "role queue requires current local plan approval" {
		t.Fatalf("unapproved coding pop = %v, want current local approval error", err)
	}
}

func TestRoleQueueHeadRejectsRevisionChangedAtHandoff(t *testing.T) {
	engine := queueHeadFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	plan := `{"id":"pending","project_id":"fixture","stage":"planning","selection":{"candidate_id":"idea","selected_at":"now"}}`
	_, err := engine.Store.DB.ExecContext(ctx, "INSERT INTO resources (kind,id,version,data,updated_at) VALUES ('execution_plans','pending',1,?,'legacy')", plan)
	requireWorkflowSuccess(t, err)

	type result struct {
		admission RoleQueueAdmission
		err       error
	}
	done := make(chan result, 1)
	go func() {
		admission, err := engine.RequestRoleQueue(ctx, "pop", RoleWork{Queue: PlannerQueue})
		done <- result{admission, err}
	}()
	var handoff rolePop
	select {
	case handoff = <-engine.rolePops:
	case early := <-done:
		t.Fatalf("pop completed before admission: %+v", early)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	// A concurrent revision commits after the HTTP-side validation and before
	// the admission loop applies its version fence.
	_, err = engine.Store.DB.ExecContext(ctx, "UPDATE resources SET version=2 WHERE kind='execution_plans' AND id='pending'")
	requireWorkflowSuccess(t, err)
	fenced := engine.admitRolePlan(ctx, handoff)
	handoff.result <- fenced
	if !errors.Is(fenced.err, store.ErrConflict) || fenced.scheduled {
		t.Fatalf("stale revision reached dispatch: %+v", fenced)
	}
	if got := <-done; got.err != nil || got.admission != (RoleQueueAdmission{Status: "waiting"}) {
		t.Fatalf("empty pop after stale candidate = %+v", got)
	}
}

func queueHeadFixture(t *testing.T) *Engine {
	t.Helper()
	database, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	requireWorkflowSuccess(t, err)
	t.Cleanup(func() { _ = database.Close() })
	repo := t.TempDir()
	submissionGit(t, repo, "init", "--quiet", "--template=")
	project := model.Project{ID: "fixture", Name: "Queue fixture", Path: repo}
	requireWorkflowSuccess(t, database.Put(t.Context(), "projects", project.ID, project, 0))
	return New(database, nil, t.TempDir())
}

func TestRoleQueuePopUsesFencedPlannerStep(t *testing.T) {
	ctx := t.Context()
	engine, task := localPlanFixture(t)
	task, version := localStoredTask(t, engine, task.ID)
	work := RoleWork{ProjectID: task.ProjectID, Queue: PlannerQueue, PlanID: task.ID, Version: version}
	if err := engine.PushRoleWork(ctx, work); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("unapproved task appeared in Planner queue: %v", err)
	}
	task.Stage = "plan_ready"
	requireWorkflowSuccess(t, engine.Store.Put(ctx, "execution_plans", task.ID, task, version))
	work.Version++
	requireWorkflowSuccess(t, engine.PushRoleWork(ctx, work))
	result := engine.popRoleWork(ctx, rolePop{work: work, caller: ctx})
	if result.err != nil || !result.scheduled {
		t.Fatalf("pop did not admit Planner publication: %+v", result)
	}
	engine.background.Wait()
	current, version := localStoredTask(t, engine, task.ID)
	if version != work.Version+1 || current.Stage != "plan_approval" {
		t.Fatalf("pop missed normal approval handoff: version=%d stage=%s", version, current.Stage)
	}
	if _, err := engine.PopRoleWork(ctx, work); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("duplicate pop ran a completed revision: %v", err)
	}
}
