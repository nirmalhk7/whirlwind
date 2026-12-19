package settingsfile

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"

	"whirlwind/internal/model"
	"whirlwind/internal/policy"
	"whirlwind/internal/store"
)

func TestFlatProjectPolicyLoadsFromOperatorSettings(t *testing.T) {
	ctx := t.Context()
	source := editorSource(t)
	repo := t.TempDir()
	if out, err := exec.Command("git", "init", "-b", "main", repo).CombinedOutput(); err != nil {
		t.Fatalf(projectFixtureInitFailure, out, err)
	}
	id := "example.test"
	root := filepath.Join(t.TempDir(), ".whirlwind", "projects", id, "qlty")
	raw := editorYAML + fmt.Sprintf(`projects:
  - path: %q
    id: example.test
    checks:
      - qlty check --all --no-fix --no-upgrade-check --no-progress --sarif
      - npm run typecheck -- --incremental false
    pre_coding:
      - npm install
      - BROWSERSLIST_ROOT_PATH=. npm run test
    post_coding:
      - BROWSERSLIST_ROOT_PATH=. npm run test
    verification_allowed_domains: [registry.npmjs.org]
    allowed_paths: "**"
    blocked_paths: "private/**"
    qlty_root: %q
`, repo, root)
	if err := os.WriteFile(source.path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	if err := source.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	record, err := source.store.Get(ctx, "projects", id)
	if err != nil {
		t.Fatal(err)
	}
	project, err := store.Decode[model.Project](record)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := source.store.Get(ctx, model.ProjectPolicyResource, id)
	if err != nil {
		t.Fatal(err)
	}
	approval, err := store.Decode[model.ProjectPolicyDocument](doc)
	if err != nil {
		t.Fatal(err)
	}
	rules, hash, err := policy.ParseManagedPolicy(id, approval.Content)
	if err != nil || !project.ManagedPolicy || project.PolicyHash != hash || rules.Quality.Root != root {
		t.Fatalf("registered policy: %+v, rules=%+v, error=%v", project, rules, err)
	}
	if len(rules.Checks) != 2 || !reflect.DeepEqual(rules.Checks[1].Command, []string{"npm", "run", "typecheck", "--", "--incremental", "false"}) {
		t.Fatalf("check commands = %+v", rules.Checks)
	}
	if rules.CodingHooks == nil {
		t.Fatal("missing coding hooks in the approved project policy")
	}
	before, after := rules.CodingHooks.Before, rules.CodingHooks.After
	if len(before) != 2 || len(after) != 1 ||
		!reflect.DeepEqual(before[0].Command, []string{"npm", "install"}) ||
		!reflect.DeepEqual(before[1].Command, []string{"npm", "run", "test"}) ||
		!reflect.DeepEqual(before[1].Command, after[0].Command) ||
		!reflect.DeepEqual(before[1].Environment, map[string]string{"BROWSERSLIST_ROOT_PATH": "."}) ||
		!reflect.DeepEqual(before[1].Environment, after[0].Environment) {
		t.Fatalf("coding hooks = %+v", rules.CodingHooks)
	}
	if !reflect.DeepEqual(rules.VerificationAllowedDomains, []string{"registry.npmjs.org"}) || rules.Sandbox != nil {
		t.Fatalf("verification domains = %v, agent sandbox = %+v", rules.VerificationAllowedDomains, rules.Sandbox)
	}
	if !policy.AllowedPath(rules, "src/app.ts") || policy.AllowedPath(rules, "private/secret.txt") {
		t.Fatal("policy failed to enforce the configured paths")
	}
}

func TestFlatProjectWithoutExtraChecksKeepsMandatoryQlty(t *testing.T) {
	doc, err := decode([]byte(editorYAML + `projects:
  - path: /checkout
    id: example.test
    checks:
    allowed_paths: "**"
    blocked_paths: ""
    qlty_root: /external/qlty
`))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := encode(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateFile(string(raw)); err != nil {
		t.Fatalf("settings round trip: %v", err)
	}
	ctx := t.Context()
	source := editorSource(t)
	repo := t.TempDir()
	if out, err := exec.Command("git", "init", "-b", "main", repo).CombinedOutput(); err != nil {
		t.Fatalf(projectFixtureInitFailure, out, err)
	}
	doc.Projects[0].Path = repo
	raw, err = encode(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(source.path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if err := source.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	record, err := source.store.Get(ctx, "projects", "example.test")
	if err != nil {
		t.Fatal(err)
	}
	project, err := store.Decode[model.Project](record)
	if err != nil {
		t.Fatal(err)
	}
	if len(project.Policy.Checks) != 1 || len(project.Policy.Checks[0].Command) < 2 ||
		project.Policy.Checks[0].Command[0] != "qlty" || project.Policy.Checks[0].Command[1] != "check" {
		t.Fatalf("mandatory check missing: %+v", project.Policy.Checks)
	}
}

func TestPolicyApprovalReplacesFlatEntryForExistingCheckoutID(t *testing.T) {
	source := editorSource(t)
	ctx := t.Context()
	repo := t.TempDir()
	if out, err := exec.Command("git", "init", "-b", "main", repo).CombinedOutput(); err != nil {
		t.Fatalf(projectFixtureInitFailure, out, err)
	}
	write := func(raw string) {
		t.Helper()
		if err := os.WriteFile(source.path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		if err := source.Refresh(ctx); err != nil {
			t.Fatal(err)
		}
	}
	write(editorYAML + fmt.Sprintf("projects: [%q]\n", repo))
	canonical, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	id := model.ProjectID(canonical)
	root := t.TempDir()
	write(editorYAML + fmt.Sprintf(`projects:
  - path: %q
    id: example.test
    allowed_paths: "**"
    qlty_root: %q
`, repo, root))
	record, err := source.store.Get(ctx, model.ProjectPolicyResource, id)
	if err != nil {
		t.Fatal(err)
	}
	content := approvedPolicyFixture + fmt.Sprintf("quality: {root: %q}\n", root)
	_, hash, err := policy.ParseManagedPolicy(id, content)
	if err != nil {
		t.Fatal(err)
	}
	err = source.store.Write(ctx, []store.Change{{
		Kind: model.ProjectPolicyResource, ID: id, Expected: record.Version,
		Value: model.ProjectPolicyDocument{ProjectID: id, Content: content, ApprovedSHA256: hash},
	}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := source.Refresh(ctx); err != nil {
		t.Fatalf("approved policy should replace the flat entry: %v", err)
	}
	record, err = source.store.Get(ctx, "projects", id)
	if err != nil {
		t.Fatal(err)
	}
	project, err := store.Decode[model.Project](record)
	if err != nil || project.PolicyHash != hash {
		t.Fatalf("approved policy did not apply to the existing project: %+v, %v", project, err)
	}
}

func TestFlatProjectRetainsBrowserCheckInApprovedPolicy(t *testing.T) {
	source := editorSource(t)
	repo := t.TempDir()
	if out, err := exec.Command("git", "init", "-b", "main", repo).CombinedOutput(); err != nil {
		t.Fatalf(projectFixtureInitFailure, out, err)
	}
	root := filepath.Join(t.TempDir(), "qlty")
	raw := editorYAML + fmt.Sprintf(`projects:
  - path: %q
    id: browser-fixture
    checks:
      - npm run unit
    playwright_checks:
      - name: mobile
        command: [npm, run, "test:browser"]
        timeout_seconds: 90
    allowed_paths: "**"
    qlty_root: %q
`, repo, root)
	if err := os.WriteFile(source.path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	if err := source.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	record, err := source.store.Get(t.Context(), "projects", "browser-fixture")
	if err != nil {
		t.Fatal(err)
	}
	project, err := store.Decode[model.Project](record)
	if err != nil {
		t.Fatal(err)
	}
	checks := project.Policy.Checks
	if !project.ManagedPolicy || len(checks) != 3 || checks[0].Name != "qlty" || checks[1].Playwright ||
		!checks[2].Playwright || checks[2].Name != "mobile" || !reflect.DeepEqual(checks[2].Command, []string{"npm", "run", "test:browser"}) {
		t.Fatalf("incorrect approved browser check alongside normal verification: %+v", checks)
	}
}
