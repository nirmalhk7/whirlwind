package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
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
	version := fmt.Sprintf("v%d", t.PlanVersion)
	root := e.projectWorktreeRoot(p)
	workspaceID := safe(t.ID)
	legacyPath := filepath.Join(root, workspaceID, version, "shared")
	// Resume an existing checkout if creation was interrupted before its
	// workspace record was saved.
	if _, err := os.Lstat(legacyPath); errors.Is(err, os.ErrNotExist) {
		workspaceID, err = e.claimWorkspaceTag(ctx, *t)
		if err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	branch := fmt.Sprintf("codex/whirlwind-%s-%s", workspaceID, version)
	worktree := filepath.Join(root, workspaceID, version, "shared")
	if err = e.worktree(ctx, p.Path, worktree, branch, base); err != nil {
		return err
	}
	worktree, err = canonicalPath(worktree)
	if err != nil {
		return fmt.Errorf("resolve shared worktree path: %w", err)
	}
	t.Base, t.Branch, t.Worktree, t.SharedWorktree = base, branch, worktree, true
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
