package workflow

import (
	"errors"
	"time"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

func (a *agentRun) codingPhase(phase string) error {
	if a.task.ID == "" {
		return nil
	}
	id := "coding-phase:" + a.task.ID
	op := model.Operation{
		Kind: "coding_phase", Subject: a.task.ID, Stage: phase,
		Input: a.task.PlanVersion, StartedAt: time.Now().UTC().Format(time.RFC3339Nano),
	}
	for i := 0; i < 5; i++ {
		current, err := a.Store.Get(a.ctx, "operations", id)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		if err := a.Store.Put(a.ctx, "operations", id, op, current.Version); !errors.Is(err, store.ErrConflict) {
			return err
		}
	}
	return store.ErrConflict
}
