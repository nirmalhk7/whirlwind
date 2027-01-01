package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sync/errgroup"

	ctxengine "whirlwind/internal/context"
	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

// code executes dependency-ready batches, preserving partial checkpoints before full-task verification.
func (e *Engine) code(ctx context.Context, p model.Project, t *model.ExecutionPlan) error {
	if t.Plan == nil {
		return errors.New("plan required")
	}
	if err := ValidateUnits(t.Plan.Units); err != nil {
		return err
	}
	if err := ValidateUnitScopes(p, t.Plan.Units); err != nil {
		return err
	}
	return e.executeUnits(ctx, p, t)
}

func (e *Engine) executeUnits(ctx context.Context, p model.Project, t *model.ExecutionPlan) error {
	if err := e.prepareWorkspace(ctx, p, t); err != nil {
		return err
	}
	if err := e.checkCodingBundle(ctx, p, *t); err != nil {
		return err
	}
	if err := e.validateIntegratedUnitCheckpoints(ctx, p, *t); err != nil {
		return err
	}
	completed := e.restoreUnits(ctx, t)
	for len(completed) < len(t.Plan.Units) {
		ready := readyUnits(t.Plan.Units, completed)
		if len(ready) == 0 {
			return errors.New("no runnable units")
		}
		limit := p.Policy.ProjectSlots
		if limit <= 0 {
			limit = e.settings(ctx).ProjectSlots
		}
		// Parallel agents need an explicit per-attempt runtime cap so one cannot
		// reserve the entire remaining task allowance ahead of its siblings.
		ready = selectUnitBatch(t.Plan.Units, ready, limit, !t.SharedWorktree && p.Policy.ParallelUnits && p.Policy.RunTimeoutSeconds > 0)
		if err := e.runUnits(ctx, p, t, ready); err != nil {
			return err
		}
		if err := e.integrateUnits(ctx, p, t, ready, completed); err != nil {
			return err
		}
	}
	return e.finishCode(ctx, p, t)
}
func (e *Engine) prepareWorkspace(ctx context.Context, p model.Project, t *model.ExecutionPlan) error {
	if t.Worktree == "" {
		e.restoreWorkspace(ctx, t)
	}
	if t.Worktree == "" {
		base, err := e.base(ctx, p)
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
func (e *Engine) restoreUnits(ctx context.Context, t *model.ExecutionPlan) map[string]bool {
	for n := range t.Plan.Units {
		unit := &t.Plan.Units[n]
		record, err := e.Store.Get(ctx, "units", unitKey(t.ID, t.PlanVersion, unit.ID))
		if err != nil {
			continue
		}
		saved, _ := store.Decode[model.Unit](record)
		if saved.Stage == "integrated" {
			*unit = saved
		}
	}
	completed := map[string]bool{}
	for _, unit := range t.Plan.Units {
		if unit.Stage == "integrated" {
			completed[unit.ID] = true
		}
	}
	return completed
}
func readyUnits(units []model.Unit, completed map[string]bool) []int {
	ready := []int{}
	for n, unit := range units {
		if !completed[unit.ID] && dependenciesComplete(unit.Dependencies, completed) {
			ready = append(ready, n)
		}
	}
	return ready
}
func dependenciesComplete(dependencies []string, completed map[string]bool) bool {
	for _, id := range dependencies {
		if !completed[id] {
			return false
		}
	}
	return true
}
func (e *Engine) runUnits(ctx context.Context, p model.Project, t *model.ExecutionPlan, ready []int) error {
	snapshot := *t
	snapshot.Plan = nil
	var units errgroup.Group
	for _, n := range ready {
		plan := jsonText(planForUnit(*t.Plan, n))
		key := unitKey(t.ID, t.PlanVersion, t.Plan.Units[n].ID)
		if _, err := e.Store.Get(ctx, "delegations", key); errors.Is(err, store.ErrNotFound) {
			allowance := p.Policy.ContextInputTokens
			if allowance <= 0 {
				allowance = ctxengine.DefaultInputAllowance
			}
			decision := map[string]any{"plan_id": t.ID, "unit": t.Plan.Units[n].ID, "objective": t.Plan.Units[n].Objective, "dependencies": t.Plan.Units[n].Dependencies, "scope": t.Plan.Units[n].AllowedPaths, "parallel": len(ready) > 1, "reason": "dependency-ready units use separate worktrees and project write policy; every attempt requires budget admission", "estimated_overhead": map[string]any{"input_allowance": allowance, "additional_batch_input_allowance": allowance * (len(ready) - 1), "method": "utf8_bytes_upper_estimate", "provider_added_context": "unknown"}, "reservation_scope": t.ID}
			if err = e.Store.Put(ctx, "delegations", key, decision, 0); err != nil && !errors.Is(err, store.ErrConflict) {
				return err
			}
		} else if err != nil {
			return err
		}
		units.Go(func() error { return e.codeUnit(ctx, p, snapshot, &t.Plan.Units[n], plan) })
	}
	return units.Wait()
}
