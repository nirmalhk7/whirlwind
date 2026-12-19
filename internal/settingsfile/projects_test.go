package settingsfile

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
	"whirlwind/internal/workflow"
)

const (
	projectFixtureInitFailure = "git init: %s %v"
	projectFixtureYAMLKey     = "projects: "
)

func TestProjectPathsOnboardGitRepositoriesAndReportInvalidPaths(t *testing.T) {
	source := editorSource(t)
	ctx := context.Background()
	repository := t.TempDir()
	repository, err := filepath.EvalSymlinks(repository)
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "init", "-b", "main", repository).CombinedOutput(); err != nil {
		t.Fatalf(projectFixtureInitFailure, out, err)
	}
	invalid := filepath.Join(t.TempDir(), "missing-repository")
	paths, _ := json.Marshal([]string{repository, invalid})
	content := editorYAML + projectFixtureYAMLKey + string(paths) + "\n"
	if err := os.WriteFile(source.path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	if err := source.Refresh(ctx); err != nil {
		t.Fatalf("path list could not be loaded: %v", err)
	}
	projects, err := source.store.List(store.WithoutSettingsSource(ctx), "projects")
	if err != nil || len(projects) != 1 {
		t.Fatalf("valid Git repository not onboarded: %+v %v", projects, err)
	}
	project, err := store.Decode[model.Project](projects[0])
	if err != nil || project.Path != repository || project.Name != filepath.Base(repository) || project.DefaultBranch != "main" {
		t.Fatalf("wrong onboarding result: %+v %v", project, err)
	}
	assertProjectStatuses(t, source, map[string]string{repository: "OK", invalid: "ERR"})
	if err := source.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	current, err := source.store.Get(store.WithoutSettingsSource(ctx), "projects", project.ID)
	if err != nil || current.Version != 1 {
		t.Fatalf("refresh re-onboarded unchanged project: %+v %v", current, err)
	}
}

func TestProjectPathsSurviveOtherSettingsSaves(t *testing.T) {
	source := editorSource(t)
	content := editorYAML + "projects: [/missing/repository]\n"
	if err := os.WriteFile(source.path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	if err := source.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	workers := source.doc.Workers
	workers.GlobalSlots = 6
	if err := source.store.Put(context.Background(), "settings", "global", workers, 1); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(source.path)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	fields, err = decodeYAML(raw)
	if err != nil {
		t.Fatal(err)
	}
	paths, ok := fields["projects"].([]any)
	if !ok || len(paths) != 1 || paths[0] != "/missing/repository" {
		t.Fatalf("settings save lost project paths: %s", raw)
	}
}

func TestRelativeProjectPathCannotOnboardDashboardWorkingDirectory(t *testing.T) {
	source := editorSource(t)
	if err := os.WriteFile(source.path, []byte(editorYAML+"projects: [.]\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := source.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	projects, err := source.store.List(context.Background(), "projects")
	if err != nil || len(projects) != 0 {
		t.Fatalf("relative path unexpectedly onboarded working directory: %+v %v", projects, err)
	}
}

func TestDuplicateProjectPathsOnboardOnce(t *testing.T) {
	source := editorSource(t)
	repository := t.TempDir()
	if out, err := exec.Command("git", "init", repository).CombinedOutput(); err != nil {
		t.Fatalf(projectFixtureInitFailure, out, err)
	}
	paths, _ := json.Marshal([]string{repository, repository})
	if err := os.WriteFile(source.path, []byte(editorYAML+projectFixtureYAMLKey+string(paths)+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := source.Refresh(context.Background()); err != nil {
		t.Fatalf("duplicate path broke settings refresh: %v", err)
	}
	projects, err := source.store.List(context.Background(), "projects")
	if err != nil || len(projects) != 1 {
		t.Fatalf("expected single registered project: %+v %v", projects, err)
	}
}

func TestProjectCodingSkillsAreLoadedFromSelectedSettings(t *testing.T) {
	ctx := t.Context()
	source := editorSource(t)
	repo := t.TempDir()
	if out, err := exec.Command("git", "init", "-b", "main", repo).CombinedOutput(); err != nil {
		t.Fatalf(projectFixtureInitFailure, out, err)
	}
	canonical, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	global := filepath.Join(t.TempDir(), "global-skill")
	projectSkill := filepath.Join(t.TempDir(), "project-skill")
	for _, directory := range []string{global, projectSkill} {
		if err := os.Mkdir(directory, 0700); err != nil {
			t.Fatal(err)
		}
	}
	raw := fmt.Sprintf(`version: 1
workers:
  global_slots: 4
  project_slots: 2
  coding_skills:
    shared: %q
providers: []
agents: {}
projects:
  - path: %q
    id: example.project
    coding_skills:
      browser-testing: %q
`, global, repo, projectSkill)
	if err := os.WriteFile(source.path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	if err := source.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	status, err := projectHealthBindings(ctx, source.store)
	if err != nil {
		t.Fatal(err)
	}
	projectID := status[repo].ProjectID
	if projectID == "" {
		projectID = status[canonical].ProjectID
	}
	if projectID == "" {
		t.Fatalf("project mapping did not register: %+v", status)
	}
	settings, err := source.store.Get(ctx, "settings", "global")
	if err != nil {
		t.Fatal(err)
	}
	var workers struct {
		ProjectCodingSkills map[string]map[string]string `json:"project_coding_skills"`
	}
	if err := json.Unmarshal(settings.Data, &workers); err != nil {
		t.Fatal(err)
	}
	if want := map[string]map[string]string{canonical: {"browser-testing": projectSkill}}; !reflect.DeepEqual(workers.ProjectCodingSkills, want) {
		t.Fatalf("canonical project skills = %#v, want %#v", workers.ProjectCodingSkills, want)
	}
	if err := os.WriteFile(source.path, []byte(editorYAML), 0600); err != nil {
		t.Fatal(err)
	}
	if err := source.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	settings, err = source.store.Get(ctx, "settings", "global")
	if err != nil {
		t.Fatal(err)
	}
	workers = struct {
		ProjectCodingSkills map[string]map[string]string `json:"project_coding_skills"`
	}{}
	if err := json.Unmarshal(settings.Data, &workers); err != nil {
		t.Fatal(err)
	}
	if len(workers.ProjectCodingSkills) != 0 {
		t.Fatalf("removed YAML project skills remained configured: %#v", workers.ProjectCodingSkills)
	}
	if err := ValidateFile(editorYAML + fmt.Sprintf("projects:\n  - %q\n", repo)); err != nil {
		t.Fatalf("legacy project mapping no longer validates: %v", err)
	}
}

func TestEncodingDoesNotExposeDerivedProjectCodingSkillsInOperatorYAML(t *testing.T) {
	doc := Document{
		Version:   1,
		Workers:   workflow.Settings{ProjectCodingSkills: map[string]map[string]string{"/repo": {"browser": "/skills/browser"}}},
		Providers: []Provider{},
		Agents:    map[string][]model.AgentChoice{},
	}
	raw, err := encode(doc)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "project_coding_skills") {
		t.Fatalf("derived per-project skill index escaped into operator YAML: %s", raw)
	}
}

func TestYAMLOnboardingQueuesSetupOnlyOnce(t *testing.T) {
	source := editorSource(t)
	repository := t.TempDir()
	if out, err := exec.Command("git", "init", repository).CombinedOutput(); err != nil {
		t.Fatalf(projectFixtureInitFailure, out, err)
	}
	paths, _ := json.Marshal([]string{repository, repository})
	if err := os.WriteFile(source.path, []byte(editorYAML+projectFixtureYAMLKey+string(paths)+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := source.Refresh(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	operations, err := source.store.List(store.WithoutSettingsSource(context.Background()), "operations")
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for _, record := range operations {
		op, err := store.Decode[model.Operation](record)
		if err != nil || op.Stage != "queued" || op.Subject == "" {
			t.Fatalf("invalid initial operation: %+v %v", op, err)
		}
		counts[op.Kind]++
	}
	if counts["project_setup"] != 1 || len(operations) != 1 {
		t.Fatalf("YAML onboarding lost or duplicated initial work: %v", counts)
	}
}

func assertProjectStatuses(t *testing.T, source *Source, expected map[string]string) {
	t.Helper()
	statuses, err := source.store.List(store.WithoutSettingsSource(context.Background()), "project_status")
	if err != nil || len(statuses) != 1 {
		t.Fatalf("configured paths not inspectable: %+v %v", statuses, err)
	}
	observed := map[string]string{}
	for _, saved := range statuses {
		var paths []struct{ Path, Status string }
		if err := json.Unmarshal(saved.Data, &paths); err != nil {
			t.Fatal(err)
		}
		for _, status := range paths {
			observed[status.Path] = status.Status
		}
	}
	if !reflect.DeepEqual(observed, expected) {
		t.Fatalf("Git path statuses wrong: %v", observed)
	}
}
