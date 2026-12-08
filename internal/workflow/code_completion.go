package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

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
		if err := scheduleHostCheckRepair(t, err); err != nil {
			return err
		}
		return e.progress(ctx, t)
	}
	if err := e.requireIntegratedQlty(ctx, p, t); err != nil {
		if !errors.Is(err, verification.ErrQltyRegression) {
			return err
		}
		if err := scheduleHostCheckRepair(t, err); err != nil {
			return err
		}
		return e.progress(ctx, t)
	}
	t.HostCheckFailures = 0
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

func scheduleHostCheckRepair(plan *model.ExecutionPlan, failure error) error {
	const maxRepairs = 2
	if plan.HostCheckFailures >= maxRepairs {
		return fmt.Errorf("%w: candidate repair exhausted after %d attempts: %w", errCodingQlty, maxRepairs, failure)
	}
	plan.HostCheckFailures++
	plan.VerifiedQltyTree = ""
	plan.Stage, plan.Error, plan.ChecksPassed = "repair", store.RedactText(failure.Error()), false
	plan.Handoff.NextAction = "Repair only the current host check failures on the existing candidate."
	return nil
}
