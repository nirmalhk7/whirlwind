package workflow

import (
	"context"
	"errors"
	"time"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

const scheduledIdeationTrigger = "cron"

func isScheduledIdeation(op model.Operation) bool {
	input, ok := op.Input.(map[string]any)
	return ok && input["trigger"] == scheduledIdeationTrigger
}

func (e *Engine) enqueueScheduledIdeation(ctx context.Context, schedule IdeationSchedule, now time.Time) error {
	slot, err := schedule.latestOccurrence(now)
	if err != nil || slot.IsZero() {
		return err
	}
	rows, err := e.Store.List(ctx, "projects")
	if err != nil {
		return err
	}
	var failures []error
	for _, row := range rows {
		if project, err := e.dispatchProject(ctx, row.ID); err != nil || !ideationSetupReady(project) {
			continue
		}
		key := model.Fingerprint([]byte(row.ID + "\x00" + slot.UTC().Format(time.RFC3339)))
		op := model.Operation{
			Kind: "ideation", Subject: row.ID, Stage: "queued", StartedAt: slot.UTC().Format(time.RFC3339),
			Input: map[string]string{"trigger": scheduledIdeationTrigger, "slot": slot.UTC().Format(time.RFC3339), "day": slot.Format("2006-01-02")},
		}
		err := e.Store.QueueIdeation(ctx, "cron-"+key, op)
		if err != nil && !errors.Is(err, store.ErrConflict) && !errors.Is(err, store.ErrIdeationDraftLimit) {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}
