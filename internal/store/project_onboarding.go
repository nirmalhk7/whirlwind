package store

import (
	"time"

	"whirlwind/internal/model"
)

// InitialProjectWork queues setup in the same transaction as registration.
func InitialProjectWork(projectID string, at time.Time) []Change {
	return []Change{
		{Kind: "operations", ID: ID(), Value: model.Operation{Kind: "project_setup", Subject: projectID, Stage: "queued", StartedAt: at.UTC().Format(time.RFC3339Nano), Input: map[string]bool{"onboarding": true}}},
	}
}
