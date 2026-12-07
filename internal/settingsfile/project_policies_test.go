package settingsfile

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"whirlwind/internal/model"
	"whirlwind/internal/policy"
	"whirlwind/internal/store"
)

const approvedPolicyFixture = "allowed_paths: [result.txt]\nrisk_rules: [{level: low, paths: [result.txt]}]\nchecks: [{name: result, command: [test, -f, result.txt]}]\n"

func TestInlineApprovedPolicyRejectsInvalidProjectID(t *testing.T) {
	const id = "../another-checkout"
	_, hash, err := policy.ParseManagedPolicy(id, approvedPolicyFixture)
	if err != nil {
		t.Fatal(err)
	}
	content := editorYAML + fmt.Sprintf("projects:\n  - path: /checkout\n    id: %q\n    policy:\n      approved_sha256: %s\n      content: %q\n", id, hash, approvedPolicyFixture)
	if err := ValidateFile(content); err == nil {
		t.Fatal("inline approval accepted an ID with path traversal")
	}
}

func TestInlineApprovedPolicyLoadsAndStaysWithProject(t *testing.T) {
	ctx := t.Context()
	source := editorSource(t)
	repo, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "init", "-b", "main", repo).CombinedOutput(); err != nil {
		t.Fatalf(projectFixtureInitFailure, out, err)
	}
	const id = "nirmalhk7.github.io"
	content := approvedPolicyFixture + "quality:\n  root: " + t.TempDir() + "\n"
	_, hash, err := policy.ParseManagedPolicy(id, content)
	if err != nil {
		t.Fatal(err)
	}
	raw := editorYAML + fmt.Sprintf("projects:\n  - path: %q\n    id: %s\n    policy:\n      approved_sha256: %s\n      content: %q\n  - /missing/legacy-checkout\n", repo, id, hash, content)
	if err := os.WriteFile(source.path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	if err := source.Refresh(ctx); err != nil {
		t.Fatalf("load inline approval: %v", err)
	}
	row, err := source.store.Get(ctx, "projects", id)
	if err != nil {
		t.Fatal(err)
	}
	project, err := store.Decode[model.Project](row)
	if err != nil || !project.ManagedPolicy || project.PolicyHash != hash {
		t.Fatalf("project did not load inline approval: %+v, %v", project, err)
	}
	updated := strings.ReplaceAll(content, "result.txt", "updated.txt")
	_, updatedHash, err := policy.ParseManagedPolicy(id, updated)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := source.store.Get(ctx, model.ProjectPolicyResource, id)
	if err != nil {
		t.Fatal(err)
	}
	change := store.Change{Kind: model.ProjectPolicyResource, ID: id, Expected: doc.Version, Value: model.ProjectPolicyDocument{
		ProjectID: id, Content: updated, ApprovedSHA256: updatedHash,
	}}
	if err := source.store.Write(ctx, []store.Change{change}, nil); err != nil {
		t.Fatal(err)
	}
	saved, err := source.File()
	if err != nil {
		t.Fatal(err)
	}
	fields, err := decodeYAML([]byte(saved.Content))
	if err != nil {
		t.Fatal(err)
	}
	projects := fields["projects"].([]any)
	entry := projects[0].(map[string]any)["policy"].(map[string]any)
	if entry["content"] != updated || entry["approved_sha256"] != updatedHash || projects[1] != "/missing/legacy-checkout" || fields["project_policies"] != nil {
		t.Fatalf("approval did not stay with its project entry: %s", saved.Content)
	}
	if err := source.Refresh(ctx); err != nil {
		t.Fatalf("reload inline approval: %v", err)
	}
	if err := ValidateFile(strings.Replace(saved.Content, "updated.txt", "tampered.txt", 1)); err == nil || !strings.Contains(err.Error(), "approval hash") {
		t.Fatalf("inline approval accepted tampering: %v", err)
	}
	duplicate := saved.Content + fmt.Sprintf("project_policies:\n  %s:\n    approved_sha256: %s\n    content: %q\n", id, updatedHash, updated)
	if err := ValidateFile(duplicate); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("settings accepted multiple approval sources: %v", err)
	}
	wrongID := "project-wrong"
	_, wrongHash, err := policy.ParseManagedPolicy(wrongID, updated)
	if err != nil {
		t.Fatal(err)
	}
	wrongBinding := strings.NewReplacer(id, wrongID, updatedHash, wrongHash).Replace(saved.Content)
	if err := os.WriteFile(source.path, []byte(wrongBinding), 0600); err != nil {
		t.Fatal(err)
	}
	if err := source.Refresh(ctx); err == nil || !strings.Contains(err.Error(), "registered as") {
		t.Fatalf("settings accepted an approval bound to another project: %v", err)
	}
}

func TestApprovedSettingsPolicyRestoresOnFreshRegistration(t *testing.T) {
	ctx := t.Context()
	source := editorSource(t)
	repository, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "init", "-b", "main", repository).CombinedOutput(); err != nil {
		t.Fatalf(projectFixtureInitFailure, out, err)
	}
	id := model.ProjectID(repository)
	content := approvedPolicyFixture + "quality:\n  root: " + t.TempDir() + "\n"
	_, hash, err := policy.ParseManagedPolicy(id, content)
	if err != nil {
		t.Fatal(err)
	}
	pathYAML, _ := json.Marshal(repository)
	contentYAML, _ := json.Marshal(content)
	raw := editorYAML + "projects: [" + string(pathYAML) + "]\nproject_policies:\n  " + id +
		":\n    approved_sha256: " + hash + "\n    content: " + string(contentYAML) + "\n"
	if err := os.WriteFile(source.path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	if err := source.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	row, err := source.store.Get(ctx, "projects", id)
	if err != nil {
		t.Fatal(err)
	}
	project, err := store.Decode[model.Project](row)
	if err != nil || !project.ManagedPolicy || project.PolicyHash != hash || project.Status != "draft" || len(project.Policy.Checks) != 1 {
		t.Fatalf("fresh project did not load approved settings policy: %+v, %v", project, err)
	}
	docRow, err := source.store.Get(ctx, policy.ManagedPolicyResource, id)
	if err != nil {
		t.Fatal(err)
	}
	document, err := store.Decode[model.ProjectPolicyDocument](docRow)
	if err != nil || document.Content != content || document.ProjectID != id {
		t.Fatalf("restored document or approval changed: %+v, %v", document, err)
	}
	operations, err := source.store.List(ctx, "operations")
	var qualified int
	for _, row := range operations {
		op, _ := store.Decode[model.Operation](row)
		if op.Kind == "project_setup" && op.Subject == id && op.Stage == "queued" {
			qualified++
		}
	}
	if err != nil || qualified != 1 {
		t.Fatalf("expected one fresh qualification, got %d: %v", qualified, err)
	}
}

func TestApprovedPolicyWritePersistsExactSettingsDocument(t *testing.T) {
	ctx := t.Context()
	source := editorSource(t)
	id := "project-fixture"
	content := approvedPolicyFixture + "quality:\n  root: " + t.TempDir() + "\n"
	_, hash, err := policy.ParseManagedPolicy(id, content)
	if err != nil {
		t.Fatal(err)
	}
	document := map[string]string{"project_id": id, "content": content, "approved_sha256": hash}
	change := store.Change{Kind: policy.ManagedPolicyResource, ID: id, Value: document}
	receipt := &store.Receipt{Key: "approval", Fingerprint: "fixture", Status: 200, Body: []byte("{}")}
	if _, err := source.store.DB.Exec("CREATE TRIGGER reject_test_approval BEFORE INSERT ON idempotency BEGIN SELECT RAISE(ABORT,'fixture receipt failed'); END"); err != nil {
		t.Fatal(err)
	}
	if err := source.store.Write(ctx, []store.Change{change}, receipt); err == nil {
		t.Fatal("approval succeeded without its receipt")
	}
	if prior, err := os.ReadFile(source.path); err != nil || string(prior) != editorYAML {
		t.Fatalf("failed approval replaced settings: %s, %v", prior, err)
	}
	if _, err := source.store.DB.Exec("DROP TRIGGER reject_test_approval"); err != nil {
		t.Fatal(err)
	}
	if err := source.store.Write(ctx, []store.Change{change}, receipt); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(source.path)
	if err != nil {
		t.Fatal(err)
	}
	fields, err := decodeYAML(raw)
	if err != nil {
		t.Fatal(err)
	}
	policies, _ := fields["project_policies"].(map[string]any)
	entry, _ := policies[id].(map[string]any)
	if entry["content"] != content || entry["approved_sha256"] != hash {
		t.Fatalf("settings failed to retain the exact policy and approval: %+v", entry)
	}
	tampered := strings.Replace(string(raw), "result.txt", "other.txt", 1)
	if err := ValidateFile(tampered); err == nil || !strings.Contains(err.Error(), "approval hash") {
		t.Fatalf("editing an approved document kept its approval: %v", err)
	}
	if err := os.WriteFile(source.path, []byte(editorYAML), 0600); err != nil {
		t.Fatal(err)
	}
	if err := source.Refresh(ctx); err == nil || !strings.Contains(err.Error(), "missing approved policy") {
		t.Fatalf("settings accepted a missing previously migrated policy: %v", err)
	}
	if _, err := source.store.Get(store.WithoutSettingsSource(ctx), policy.ManagedPolicyResource, id); err != nil {
		t.Fatalf("invalid settings deleted the cached approval: %v", err)
	}
}
