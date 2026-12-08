package workflow

import (
	"context"
	"errors"
	"time"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

// Retire unstarted requests from earlier supervisors while keeping their run history.
func (e *Engine) retireQueuedIdeation(ctx context.Context) error {
	records, err := e.Store.QueuedIdeationOperations(ctx)
	if err != nil {
		return err
	}
	for _, record := range records {
		op, err := store.Decode[model.Operation](record)
		if err != nil {
			return err
		}
		op.Stage, op.Error = "interrupted", "Ideation now starts on its configured schedule"
		op.FinishedAt = time.Now().UTC().Format(time.RFC3339Nano)
		if err := e.Store.Put(ctx, "operations", record.ID, op, record.Version); err != nil && !errors.Is(err, store.ErrConflict) {
			return err
		}
	}
	return nil
}
