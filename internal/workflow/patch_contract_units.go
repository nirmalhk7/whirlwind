package workflow

import (
	"fmt"

	"whirlwind/internal/model"
	"whirlwind/internal/provider"
	"whirlwind/internal/store"
)

func (r *unitRun) validateContractUnit(unit model.Unit) error {
	if r.task.Plan == nil || r.task.Plan.PatchContract == nil {
		return nil
	}
	_, err := inspectContractDelta(r.ctx, unit.Worktree, unit.Base, unit.Commit, r.project.Policy, r.task.Plan.PatchContract.ProtectedPaths, unit.AllowedPaths)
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
	record, _ := r.Store.Get(r.ctx, "units", key)
	return r.Store.Write(r.ctx, []store.Change{{Kind: "units", ID: key, Value: *r.unit, Expected: record.Version}, {Kind: "checkpoints", ID: store.ID(), Value: map[string]any{"plan_id": r.task.ID, "unit": r.unit.ID, "commit": r.unit.Commit, "session": out.SessionID, "attempt_id": out.AttemptID, "plan_version": r.task.PlanVersion}}}, nil)
}
