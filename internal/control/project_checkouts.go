package control

import (
	"context"
	"encoding/json"

	"whirlwind/internal/github"
	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

// CheckProjectCheckouts refreshes Git health for a dashboard snapshot without
// changing stored onboarding records, including in offline inspection.
func CheckProjectCheckouts(ctx context.Context, snapshot Snapshot) error {
	var statuses []model.ProjectStatus
	bindings := make(map[string][]model.ProjectStatus)
	for _, row := range snapshot["project_status"] {
		saved, err := store.Decode[[]model.ProjectStatus](row)
		if err != nil {
			return err
		}
		for _, status := range saved {
			if status.ProjectID == "" {
				status.Status = "ERR"
				statuses = append(statuses, status)
				continue
			}
			bindings[status.ProjectID] = append(bindings[status.ProjectID], status)
		}
	}
	for _, row := range snapshot["projects"] {
		project, err := store.Decode[model.Project](row)
		if err != nil {
			return err
		}
		statuses = append(statuses, github.ProjectCheckoutStatus(ctx, project, bindings[project.ID]))
	}
	data, err := json.Marshal(statuses)
	if err == nil {
		snapshot["project_status"] = []model.Record{{ID: "configured", Data: data}}
	}
	return err
}
