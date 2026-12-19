package control

import (
	"errors"

	"whirlwind/internal/model"
)

// LocalPushPreview describes the exact stored local-delivery tuple that a
// future operator-authorized GitHub push would need to preserve.
type LocalPushPreview struct {
	Repository     string `json:"repository"`
	Branch         string `json:"branch"`
	Commit         string `json:"commit"`
	Tree           string `json:"tree"`
	ReviewID       string `json:"review_id"`
	VerificationID string `json:"verification_id"`
	PolicyHash     string `json:"policy_hash"`
	Supported      bool   `json:"supported"`
	Reason         string `json:"reason"`
}

// BuildLocalPushPreview validates the completed delivery receipt and reports
// the exact remote target. Push remains unavailable until an exact-SHA adapter
// can be verified end to end.
func BuildLocalPushPreview(task model.ExecutionPlan, project model.Project) (LocalPushPreview, error) {
	delivery := task.Delivery
	if delivery == nil || delivery.Stage != "complete" {
		return LocalPushPreview{}, errors.New("local finalization push preview requires a stored delivery")
	}
	if project.ID != task.ProjectID || project.Repo == "" || project.RemoteURL == "" || delivery.Branch == "" ||
		!model.ValidGitObjectID(delivery.DeliveryCommit) || !model.ValidGitObjectID(delivery.Tree) ||
		delivery.ReviewedCommit != task.ReviewedCommit ||
		delivery.ReviewID == "" || delivery.ReviewID != task.ReviewID ||
		delivery.VerificationID == "" || delivery.VerificationID != task.VerificationID ||
		delivery.PolicyHash == "" || delivery.PolicyHash != project.PolicyHash {
		return LocalPushPreview{}, errors.New("stored delivery no longer matches accepted review evidence")
	}
	return LocalPushPreview{
		Repository: project.Repo, Branch: delivery.Branch,
		Commit: delivery.DeliveryCommit, Tree: delivery.Tree, ReviewID: delivery.ReviewID,
		VerificationID: delivery.VerificationID, PolicyHash: delivery.PolicyHash,
		Supported: false,
		Reason:    "exact-SHA GitHub push adapter is unavailable; no remote write was attempted",
	}, nil
}
