package workflow

import (
	"errors"
	"math"
	"time"

	"whirlwind/internal/model"
)

// Host-side agent preparation has its own ceiling before any provider attempt.
const preparationJobTimeout = 5 * time.Minute

const attemptWallClockLimit = 5 * time.Minute

func (a *agentRun) attemptTimeoutLimit() time.Duration {
	if a.attemptTimeout > 0 {
		return a.attemptTimeout
	}
	// An operator-approved Coding budget can include long independent checks.
	// Other roles and projects without an explicit budget retain the default.
	if a.input.Role == "code" && a.project.ManagedPolicy {
		seconds := min(int64(a.project.Policy.RunTimeoutSeconds), math.MaxInt64/int64(time.Second))
		if configured := time.Duration(seconds) * time.Second; configured > attemptWallClockLimit {
			return configured
		}
	}
	return attemptWallClockLimit
}

func attemptDeadline(attempt model.Attempt) (time.Time, error) {
	if attempt.DeadlineAt != "" {
		deadline, err := time.Parse(time.RFC3339Nano, attempt.DeadlineAt)
		if err != nil {
			return time.Time{}, errors.New("invalid persisted attempt deadline")
		}
		return deadline, nil
	}
	if attempt.StartedAt == "" {
		return time.Time{}, errors.New("attempt start time is missing")
	}
	started, err := time.Parse(time.RFC3339Nano, attempt.StartedAt)
	if err != nil {
		return time.Time{}, errors.New("invalid persisted attempt start time")
	}
	return started.Add(attemptWallClockLimit), nil
}

// Planning and discovery use their own persisted attempt deadlines and skip the
// secondary task runtime reservation clock. Connectivity probes stay separate.
func (a *agentRun) timeLimitedPreparation() bool {
	if a.input.Purpose == "provider_test" {
		return false
	}
	return a.input.Role == "ideate" || a.input.Role == "plan"
}
