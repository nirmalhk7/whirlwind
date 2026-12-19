package workflow

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"whirlwind/internal/execution"
	"whirlwind/internal/model"
	"whirlwind/internal/process"
	"whirlwind/internal/provider"
)

func TestCodingAgentReceivesOnlyConfiguredSkillRoots(t *testing.T) {
	h := newRetryHarness(t)
	ctx := context.Background()
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	skill := writeCodingSkillFixture(t, parent, "browser-testing")
	projectSkill := writeCodingSkillFixture(t, parent, "project-browser-testing")
	otherSkill := writeCodingSkillFixture(t, parent, "other-project-skill")
	_ = writeCodingSkillFixture(t, parent, "private-skill")
	config := map[string]any{
		"coding_skills": map[string]string{"browser-testing": skill},
		"project_coding_skills": map[string]map[string]string{
			h.project.Path:                           {"project-browser-testing": projectSkill},
			filepath.Join(parent, "another-project"): {"other-project-skill": otherSkill},
		},
		"global_slots":  4,
		"project_slots": 2,
	}
	current, err := h.engine.Store.Get(ctx, "settings", "global")
	if err != nil {
		t.Fatal(err)
	}
	if err := h.engine.Store.Put(ctx, "settings", "global", config, current.Version); err != nil {
		t.Fatal(err)
	}
	var delivered provider.Input
	h.engine.Adapter = func(model.Provider) provider.Adapter {
		return connectionAdapterFunc(func(_ context.Context, input provider.Input, _ provider.Hooks) (provider.Output, error) {
			delivered = input
			return provider.Output{Text: `{"score":9,"findings":[],"summary":"fixture"}`}, nil
		})
	}
	for _, tc := range []struct {
		name      string
		role      string
		readOnly  bool
		purpose   string
		wantSkill bool
	}{
		{name: "writable Coding", role: "code", wantSkill: true},
		{name: "review", role: "review", readOnly: true},
		{name: "read-only Coding", role: "code", readOnly: true},
		{name: "provider test", role: "code", purpose: "provider_test"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			delivered = provider.Input{}
			output, err := h.engine.agent(ctx, h.project, h.task, provider.Input{Role: tc.role, ReadOnly: tc.readOnly, Purpose: tc.purpose, CWD: h.cwd, Prompt: "fixture"})
			if err != nil {
				t.Fatal(err)
			}
			manifest, _ := readCapabilityManifest(t, h.engine.Store, output.AttemptID)
			for _, file := range []string{filepath.Join(skill, "SKILL.md"), filepath.Join(projectSkill, "SKILL.md")} {
				if got := strings.Contains(delivered.Prompt, file); got != tc.wantSkill {
					t.Errorf("skill %q discovery in the %s prompt = %t, want %t", file, tc.name, got, tc.wantSkill)
				}
			}
			for _, root := range []string{skill, projectSkill} {
				if got := slices.Contains(manifest.Filesystem.ReadRoots, root); got != tc.wantSkill {
					t.Errorf("skill root %q read grant in the %s manifest = %t, want %t", root, tc.name, got, tc.wantSkill)
				}
			}
			if slices.Contains(manifest.Filesystem.ReadRoots, parent) || slices.Contains(manifest.Filesystem.ReadRoots, otherSkill) || strings.Contains(delivered.Prompt, "private-skill") || strings.Contains(delivered.Prompt, otherSkill) {
				t.Error("agent received authority outside the configured skill")
			}
			if slices.Contains(manifest.Filesystem.WriteRoots, projectSkill) || slices.Contains(manifest.Filesystem.WriteRoots, skill) {
				t.Errorf("the %s role received write access to a Coding skill", tc.name)
			}
		})
	}
}

func TestCodingAgentRejectsConflictingGlobalAndProjectSkillNames(t *testing.T) {
	h := newRetryHarness(t)
	ctx := context.Background()
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	global := writeCodingSkillFixture(t, parent, "global-skill")
	project := writeCodingSkillFixture(t, parent, "project-skill")
	current, err := h.engine.Store.Get(ctx, "settings", "global")
	if err != nil {
		t.Fatal(err)
	}
	config := map[string]any{
		"coding_skills":         map[string]string{"browser-testing": global},
		"project_coding_skills": map[string]map[string]string{h.project.Path: {"browser-testing": project}},
		"global_slots":          4,
		"project_slots":         2,
	}
	if err := h.engine.Store.Put(ctx, "settings", "global", config, current.Version); err != nil {
		t.Fatal(err)
	}
	_, err = h.engine.agent(ctx, h.project, h.task, provider.Input{Role: "code", CWD: h.cwd, Prompt: "fixture"})
	if err == nil || !strings.Contains(err.Error(), "conflicting Coding skill") {
		t.Fatalf("conflicting global/project skill names error = %v", err)
	}
}

func TestNativeCodingSkillReadGrantDeniesWrites(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("native Nono write-denial check runs on macOS; workflow profile assertions cover other platforms")
	}
	h := newRetryHarness(t)
	t.Setenv("WHIRLWIND_EXECUTION_LAUNCHER", "")
	t.Setenv("WHIRLWIND_OPENSHELL_CLI", "")
	ctx := context.Background()
	skill := writeCodingSkillFixture(t, t.TempDir(), "browser-testing")
	resolvedSkill, err := filepath.EvalSymlinks(skill)
	if err != nil {
		t.Fatal(err)
	}
	skill = resolvedSkill
	settings := h.engine.settings(ctx)
	settings.ProjectCodingSkills = map[string]map[string]string{h.project.Path: {"browser-testing": skill}}
	current, err := h.engine.Store.Get(ctx, "settings", "global")
	if err != nil {
		t.Fatal(err)
	}
	if err := h.engine.Store.Put(ctx, "settings", "global", settings, current.Version); err != nil {
		t.Fatal(err)
	}
	run := &agentRun{Engine: h.engine, ctx: ctx, project: h.project, task: h.task, input: provider.Input{Role: "code", CWD: h.cwd}}
	if err := run.prepareExecutionProfile(model.Provider{ID: "fixture", Kind: "acp"}); err != nil {
		t.Fatal(err)
	}
	profile := *run.input.Execution
	if !execution.IsNonoLauncher(profile.Launcher) {
		t.Fatalf("native probe received launcher %q", profile.Launcher)
	}
	if !slices.Contains(profile.ReadRoots, skill) || slices.Contains(profile.WriteRoots, skill) {
		t.Fatalf("Coding skill grants: read=%v write=%v", profile.ReadRoots, profile.WriteRoots)
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skipf("native runtime probe needs Node.js: %v", err)
	}
	profile.ReadRoots = append(profile.ReadRoots, node)
	script := `const fs = require("node:fs"); fs.readFileSync(process.argv[1], "utf8"); try { fs.writeFileSync(process.argv[2], "changed"); process.exit(2); } catch (error) { if (!["EACCES", "EPERM"].includes(error.code)) throw error; process.stdout.write("readable:denied"); }`
	var output strings.Builder
	probeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	command, err := execution.Command(probeCtx, []string{node, "-e", script, filepath.Join(skill, "SKILL.md"), filepath.Join(skill, "write-probe")}, profile)
	if err != nil {
		t.Fatal(err)
	}
	command.Stdout, command.Stderr = &output, &output
	if err := process.Run(command); err != nil || output.String() != "readable:denied" {
		t.Fatalf("native read/write probe = %q, %v; want readable:denied", output.String(), err)
	}
	if _, err := os.Stat(filepath.Join(skill, "write-probe")); !os.IsNotExist(err) {
		t.Fatalf("native Coding skill write probe created a file: %v", err)
	}
}

func writeCodingSkillFixture(t *testing.T, parent, name string) string {
	t.Helper()
	directory := filepath.Join(parent, name)
	if err := os.Mkdir(directory, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "SKILL.md"), []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	return directory
}
