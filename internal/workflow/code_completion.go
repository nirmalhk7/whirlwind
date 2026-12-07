package workflow

import (
	"context"
	"encoding/json"
	"errors"

	"whirlwind/internal/execution"
	"whirlwind/internal/model"
	"whirlwind/internal/store"
	"whirlwind/internal/verification"
)

func (e *Engine) finishCode(ctx context.Context, p model.Project, t *model.ExecutionPlan) error {
	t.Handoff.Worktree = t.Worktree
	t.Handoff.Branch = t.Branch
	t.Handoff.NextAction = "verify full implementation"
	if err := e.requireTDDEvidence(ctx, *t); err != nil {
		if !errors.Is(err, errMissingTDDEvidence) {
			return err
		}
		t.Stage, t.Error, t.ChecksPassed = "repair", err.Error(), false
		t.Handoff.NextAction = "Refresh the regression evidence on the existing candidate."
		return e.progress(ctx, t)
	}
	if err := e.verify(ctx, p, t); err != nil {
		if errors.Is(err, store.ErrPersistence) || errors.Is(err, verification.ErrJobSetup) || errors.Is(err, execution.ErrSandbox) {
			return err
		}
		t.Stage = "repair"
		t.Error = err.Error()
		t.ChecksPassed = false
		return e.progress(ctx, t)
	}
	t.Handoff.CompletedWork = append(t.Handoff.CompletedWork, t.Plan.Objective)
	records, _ := e.Store.List(ctx, "checkpoints")
	for _, r := range records {
		var checkpoint struct {
			Task    string `json:"plan_id"`
			Version int    `json:"plan_version"`
		}
		_ = json.Unmarshal(r.Data, &checkpoint)
		if checkpoint.Task == t.ID && checkpoint.Version == t.PlanVersion {
			t.Handoff.Checkpoints = append(t.Handoff.Checkpoints, r.ID)
		}
	}
	return nil
}
