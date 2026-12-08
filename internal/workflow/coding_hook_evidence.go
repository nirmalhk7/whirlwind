package workflow

import (
	"context"
	"encoding/json"
	"errors"

	"whirlwind/internal/store"
	"whirlwind/internal/verification"
)

func (a *agentAttempt) saveCodingQlty(ctx context.Context, phase, check string, sarif []byte) error {
	if a.input.Role != "code" || (phase != "pre_coding" && phase != "post_coding") {
		return errors.New("Qlty hook evidence requires a coding attempt and phase")
	}
	findings, err := verification.SARIFHookFindings(sarif)
	if err != nil {
		return err
	}
	record, err := store.SafeJSON(map[string]any{
		"plan_id": a.task.ID, "plan_version": a.task.PlanVersion,
		"project_id": a.project.ID, "attempt_id": a.id,
		"phase": phase, "check_id": check, "findings": findings,
	})
	if err != nil {
		return err
	}
	return a.Store.Put(ctx, "coding_hook_findings", store.ID(), json.RawMessage(record), 0)
}
