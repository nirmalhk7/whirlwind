package workflow

import (
	"context"
	"fmt"
	"time"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

func nextExecutionGeneration(ctx context.Context, database *store.Store, episodeID string) (int, error) {
	records, err := database.List(ctx, "sessions")
	if err != nil {
		return 0, err
	}
	generation := 0
	for _, record := range records {
		attempt, err := store.Decode[model.Attempt](record)
		if err != nil {
			return 0, err
		}
		if attempt.RecoveryEpisodeID == episodeID && attempt.ExecutionGeneration > generation {
			generation = attempt.ExecutionGeneration
		}
	}
	return generation + 1, nil
}

func sameRuntimeOwner(current, expected model.Attempt) bool {
	return !current.Finished && current.Status == "running" && sameAttemptOwner(current, expected)
}

func runtimeLeaseActive(current model.Attempt, at time.Time) bool {
	return checkRuntimeLease(current, at) == nil
}

func checkRuntimeLease(current model.Attempt, at time.Time) error {
	expires, err := time.Parse(time.RFC3339Nano, current.LeaseExpiresAt)
	if err != nil || !at.Before(expires) {
		return fmt.Errorf("%w: runtime lease expired or invalid (expiry=%s observed=%s)", store.ErrConflict, current.LeaseExpiresAt, at.Format(time.RFC3339Nano))
	}
	if current.WorkerHeartbeatAt != "" {
		heartbeat, err := time.Parse(time.RFC3339Nano, current.WorkerHeartbeatAt)
		if err != nil || at.Before(heartbeat) {
			return fmt.Errorf("%w: runtime clock precedes last heartbeat or heartbeat is invalid (heartbeat=%s observed=%s)", store.ErrConflict, current.WorkerHeartbeatAt, at.Format(time.RFC3339Nano))
		}
	}
	return nil
}

func sameAttemptOwner(current, expected model.Attempt) bool {
	return current.AttemptID == expected.AttemptID && current.ExecutionID == expected.ExecutionID && current.Owner == expected.Owner && current.ExecutionGeneration == expected.ExecutionGeneration
}
