package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

func (e *Engine) prepareWorkspace(ctx context.Context, p model.Project, t *model.ExecutionPlan) error {
	if t.Worktree == "" {
		e.restoreWorkspace(ctx, t)
	}
	if t.Worktree == "" {
		if err := e.createCodingWorkspace(ctx, p, t); err != nil {
			return err
		}
	}
	if err := validateCodingBase(t); err != nil {
		return err
	}
	key := fmt.Sprintf("%s:%d", t.ID, t.PlanVersion)
	record, lookupErr := e.Store.Get(ctx, "workspaces", key)
	if record.Version == 0 {
		if errors.Is(lookupErr, store.ErrNotFound) {
			e.freezeCandidatePilot(ctx, p, *t)
		}
		return e.Store.Put(ctx, "workspaces", key, workspaceRecord{t.Base, t.Branch, t.Worktree, t.SharedWorktree}, 0)
	}
	return nil
}

type workspaceRecord struct {
	Base, Branch, Path string
	Shared             bool
}

func (e *Engine) restoreWorkspace(ctx context.Context, t *model.ExecutionPlan) {
	record, err := e.Store.Get(ctx, "workspaces", fmt.Sprintf("%s:%d", t.ID, t.PlanVersion))
	if err != nil {
		return
	}
	var saved workspaceRecord
	if json.Unmarshal(record.Data, &saved) == nil {
		t.Base = saved.Base
		t.Branch = saved.Branch
		t.Worktree = saved.Path
		t.SharedWorktree = saved.Shared
	}
}
func (e *Engine) createCodingWorkspace(ctx context.Context, p model.Project, t *model.ExecutionPlan) error {
	base, err := e.codingBase(ctx, p, t)
	if err != nil {
		return err
	}
	t.Base = base
	t.Branch = fmt.Sprintf("codex/whirlwind-%s-v%d", t.ID, t.PlanVersion)
	t.SharedWorktree = true
	t.Worktree = filepath.Join(e.projectWorktreeRoot(p), safe(t.ID), fmt.Sprintf("v%d", t.PlanVersion), "shared")
	if err = e.worktree(ctx, p.Path, t.Worktree, t.Branch, base); err != nil {
		return err
	}
	t.Worktree, err = canonicalPath(t.Worktree)
	if err != nil {
		return fmt.Errorf("resolve shared worktree path: %w", err)
	}
	return nil
}

func validateCodingBase(task *model.ExecutionPlan) error {
	if task.Plan == nil || task.Plan.PatchContract == nil {
		return nil
	}
	approval := task.Plan.Approval
	if approval == nil || !flightObjectID(approval.PatchBase) || task.Base != approval.PatchBase {
		return fmt.Errorf("%w: saved workspace differs from the patch contract base", store.ErrConflict)
	}
	return nil
}
