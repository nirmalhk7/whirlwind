package workflow

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"whirlwind/internal/control"
	"whirlwind/internal/model"
	"whirlwind/internal/provider"
	"whirlwind/internal/store"
)

func TestCheckoutInvalidatedAfterDashboardSnapshotBlocksWorkers(t *testing.T) {
	ctx := t.Context()
	e, task, repo := testEngine(t)
	requireWorkflowSuccess(t, e.Store.Put(ctx, "project_status", "configured", []model.ProjectStatus{
		{Path: repo, ProjectID: task.ProjectID, Status: "OK"},
	}, 0))
	assertDashboardGitStatus(t, e, "OK")
	requireWorkflowSuccess(t, os.Rename(filepath.Join(repo, ".git"), filepath.Join(filepath.Dir(repo), "saved-git")))
	e.Adapter = func(model.Provider) provider.Adapter {
		t.Error("worker attempted to launch against an invalid repository")
		return fakeAgent{}
	}
	for _, stage := range []string{"planning", "coding", "repair", "review", "submitting"} {
		row, err := e.Store.Get(ctx, "execution_plans", task.ID)
		requireWorkflowSuccess(t, err)
		task.Stage = stage
		requireWorkflowSuccess(t, e.Store.Put(ctx, "execution_plans", task.ID, task, row.Version))
		work := RoleWork{ProjectID: task.ProjectID, PlanID: task.ID, Queue: roleQueue(stage), Version: row.Version + 1}
		if _, err := e.PopRoleWork(ctx, work); !errors.Is(err, ErrProjectCheckout) {
			t.Fatalf("%s queue accepted stale dashboard health: %v", stage, err)
		}
		if err := e.Step(ctx, task.ID); !errors.Is(err, ErrProjectCheckout) {
			t.Fatalf("%s direct step accepted stale dashboard health: %v", stage, err)
		}
		e.dispatch(ctx)
		e.background.Wait()
	}
	project, err := e.Project(ctx, task.ProjectID)
	requireWorkflowSuccess(t, err)
	if err := e.Ideate(ctx, project, "2026-12-06"); !errors.Is(err, ErrProjectCheckout) {
		t.Fatalf("direct ideation accepted stale project: %v", err)
	}
	queued := model.Operation{Kind: "ideation", Subject: project.ID, Stage: "queued"}
	requireWorkflowSuccess(t, e.Store.Put(ctx, "operations", "queued-ideation", queued, 0))
	e.dispatchQueuedIdeation(ctx)
	e.background.Wait()
	op, err := e.Store.Get(ctx, "operations", "queued-ideation")
	requireWorkflowSuccess(t, err)
	if op.Version != 1 {
		t.Fatal("background Ideation claimed work against an invalid checkout")
	}
	rows, err := e.Store.List(ctx, "sessions")
	requireWorkflowSuccess(t, err)
	if len(rows) != 0 {
		t.Fatalf("%d worker sessions started after checkout invalidation", len(rows))
	}
	assertDashboardGitStatus(t, e, "ERR")
}

func assertDashboardGitStatus(t *testing.T, e *Engine, want string) {
	t.Helper()
	snapshot, err := control.Inspect(t.Context(), e.Store)
	requireWorkflowSuccess(t, err)
	requireWorkflowSuccess(t, control.CheckProjectCheckouts(t.Context(), snapshot))
	rows, err := store.Decode[[]model.ProjectStatus](snapshot["project_status"][0])
	requireWorkflowSuccess(t, err)
	if len(rows) != 1 || rows[0].Status != want {
		t.Fatalf("dashboard Git status = %v; want %q", rows, want)
	}
}
