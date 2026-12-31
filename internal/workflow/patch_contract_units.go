package workflow

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"whirlwind/internal/model"
	"whirlwind/internal/provider"
	"whirlwind/internal/store"
)

func (e *Engine) approvedUnitWorkerSnapshot(ctx context.Context, task model.ExecutionPlan) (model.ExecutionPlan, error) {
	if task.Plan == nil {
		return task, errors.New("unit workers require the approved plan")
	}
	if task.Plan.PatchContract == nil {
		return task, nil
	}
	frozen, err := e.loadFrozenPlan(ctx, task)
	if err != nil {
		return task, err
	}
	task.Plan = &frozen
	return task, nil
}

func (r *unitRun) validateContractUnit(unit model.Unit) error {
	plan := r.task.Plan
	if plan == nil {
		return errors.New("unit checkpoint requires the approved plan")
	}
	if plan.PatchContract == nil {
		return nil
	}
	return r.validateApprovedUnitDelta(plan, unit)
}

func (r *unitRun) validateApprovedUnitDelta(plan *model.PlanSpecification, unit model.Unit) error {
	index := slices.IndexFunc(plan.Units, func(approved model.Unit) bool { return approved.ID == unit.ID })
	if index < 0 || !unitSpecificationMatches(unit, plan.Units[index]) {
		return fmt.Errorf("unit %s differs from the approved patch contract scope", unit.ID)
	}
	_, err := inspectContractDelta(r.ctx, unit.Worktree, unit.Base, unit.Commit, r.project.Policy, plan.PatchContract.ProtectedPaths, plan.Units[index].AllowedPaths)
	if err != nil {
		return fmt.Errorf("unit %s: %w", unit.ID, err)
	}
	return nil
}

func (r *unitRun) saveCompletedUnit(out provider.Output) error {
	if err := r.validateContractUnit(*r.unit); err != nil {
		return err
	}
	r.unit.AttemptID = out.AttemptID
	r.unit.Stage = "complete"
	key := unitKey(r.task.ID, r.task.PlanVersion, r.unit.ID)
	record, err := r.Store.Get(r.ctx, "units", key)
	if err != nil {
		return fmt.Errorf("load running unit checkpoint before completion: %w", err)
	}
	return r.Store.Write(r.ctx, []store.Change{{Kind: "units", ID: key, Value: *r.unit, Expected: record.Version}, {Kind: "checkpoints", ID: store.ID(), Value: map[string]any{"plan_id": r.task.ID, "unit": r.unit.ID, "commit": r.unit.Commit, "session": out.SessionID, "attempt_id": out.AttemptID, "plan_version": r.task.PlanVersion}}}, nil)
}
