package control

import (
	"encoding/json"
	"strings"
	"testing"

	"whirlwind/internal/model"
)

func TestLocalPushPreviewShowsReceiptTupleAndBlocksUnavailableAdapter(t *testing.T) {
	commit := strings.Repeat("a", 40)
	tree := strings.Repeat("b", 40)
	task := model.ExecutionPlan{
		ID: "plan-1", ProjectID: "project-1", ReviewedCommit: commit,
		ReviewID: "review-1", VerificationID: "verification-1",
		Delivery: &model.LocalDelivery{
			Stage: "complete", Branch: "whirlwind/plan-1", DeliveryCommit: commit, Tree: tree,
			ReviewedCommit: commit, ReviewID: "review-1", VerificationID: "verification-1", PolicyHash: "policy-1",
		},
	}
	project := model.Project{ID: "project-1", Repo: "acme/widget", RemoteURL: "https://user:token@github.com/acme/widget.git", PolicyHash: "policy-1"}

	preview, err := BuildLocalPushPreview(task, project)
	if err != nil {
		t.Fatalf("BuildLocalPushPreview() error = %v", err)
	}
	if preview.Repository != "acme/widget" || preview.Branch != "whirlwind/plan-1" || preview.Commit != commit || preview.Tree != tree {
		t.Fatalf("preview target = %#v, want exact stored repository/branch/commit/tree", preview)
	}
	if preview.Supported || preview.Reason != "exact-SHA GitHub push adapter is unavailable; no remote write was attempted" {
		t.Fatalf("preview capability = (%t, %q), want unsupported with no-write reason", preview.Supported, preview.Reason)
	}
	encoded, err := json.Marshal(preview)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "token") {
		t.Fatalf("preview exposed remote URL credentials: %s", encoded)
	}
	preview.Commit = strings.Repeat("c", 40)
	task.Delivery.DeliveryCommit = preview.Commit
	if _, err := BuildLocalPushPreview(task, project); err != nil {
		t.Fatalf("preview valid finalized commit with accepted tree: %v", err)
	}
}

func TestFinalizationReportSerializesPushPreviewForLocalControl(t *testing.T) {
	report := FinalizationReport{Push: &LocalPushPreview{
		Repository: "acme/widget", Branch: "whirlwind/plan-1", Commit: strings.Repeat("a", 40),
		Tree: strings.Repeat("b", 40), Supported: false, Reason: "exact-SHA GitHub push adapter is unavailable",
	}}
	encoded, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	var preview LocalPushPreview
	if err := json.Unmarshal(decoded["push_preview"], &preview); err != nil {
		t.Fatalf("decode finalization push preview: %v", err)
	}
	if preview.Repository != "acme/widget" || preview.Branch != "whirlwind/plan-1" || preview.Commit != strings.Repeat("a", 40) || preview.Tree != strings.Repeat("b", 40) || preview.Supported {
		t.Fatalf("serialized push preview = %#v", preview)
	}
}

func TestLocalPushPreviewRejectsChangedReceiptEvidence(t *testing.T) {
	commit := strings.Repeat("a", 40)
	task := model.ExecutionPlan{
		ID: "plan-1", ProjectID: "project-1", ReviewedCommit: commit,
		ReviewID: "review-1", VerificationID: "verification-1",
		Delivery: &model.LocalDelivery{
			Stage: "complete", Branch: "whirlwind/plan-1", DeliveryCommit: commit, Tree: strings.Repeat("b", 40),
			ReviewedCommit: commit, ReviewID: "review-changed", VerificationID: "verification-1", PolicyHash: "policy-1",
		},
	}
	project := model.Project{ID: "project-1", Repo: "acme/widget", RemoteURL: "https://github.com/acme/widget.git", PolicyHash: "policy-1"}
	if _, err := BuildLocalPushPreview(task, project); err == nil || !strings.Contains(err.Error(), "stored delivery no longer matches accepted review evidence") {
		t.Fatalf("BuildLocalPushPreview() error = %v, want stale review receipt error", err)
	}
}

func TestLocalPushPreviewAcceptsSHA256GitObjectIDs(t *testing.T) {
	commit := strings.Repeat("a", 64)
	tree := strings.Repeat("b", 64)
	task := model.ExecutionPlan{
		ID: "plan-1", ProjectID: "project-1", ReviewedCommit: commit,
		ReviewID: "review-1", VerificationID: "verification-1",
		Delivery: &model.LocalDelivery{
			Stage: "complete", Branch: "whirlwind/plan-1", DeliveryCommit: commit, Tree: tree,
			ReviewedCommit: commit, ReviewID: "review-1", VerificationID: "verification-1", PolicyHash: "policy-1",
		},
	}
	project := model.Project{ID: "project-1", Repo: "acme/widget", RemoteURL: "https://github.com/acme/widget.git", PolicyHash: "policy-1"}
	if _, err := BuildLocalPushPreview(task, project); err != nil {
		t.Fatalf("BuildLocalPushPreview() rejected SHA-256 Git objects: %v", err)
	}
}

func TestLocalPushPreviewRejectsAbbreviatedReceiptCommit(t *testing.T) {
	commit := strings.Repeat("a", 40)
	task := model.ExecutionPlan{
		ID: "plan-1", ProjectID: "project-1", ReviewedCommit: commit,
		ReviewID: "review-1", VerificationID: "verification-1",
		Delivery: &model.LocalDelivery{
			Stage: "complete", Branch: "whirlwind/plan-1", DeliveryCommit: commit[:12], Tree: strings.Repeat("b", 40),
			ReviewedCommit: commit, ReviewID: "review-1", VerificationID: "verification-1", PolicyHash: "policy-1",
		},
	}
	project := model.Project{ID: "project-1", Repo: "acme/widget", RemoteURL: "https://github.com/acme/widget.git", PolicyHash: "policy-1"}
	if _, err := BuildLocalPushPreview(task, project); err == nil {
		t.Fatal("BuildLocalPushPreview() accepted an abbreviated receipt commit")
	}
}
