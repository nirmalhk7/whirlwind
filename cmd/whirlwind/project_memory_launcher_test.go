package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
	"whirlwind/internal/workflow"
)

func TestProjectMemoryThroughLauncher(t *testing.T) {
	if os.Getenv("WHIRLWIND_TEST_SEEDED_PTY") != "1" {
		t.Skip("set WHIRLWIND_TEST_SEEDED_PTY=1 to test the shipped launcher")
	}
	f := newProjectMemoryLaunchFixture(t)
	f.verifyMemoryCommands(t)
}

type projectMemoryLaunchFixture struct {
	root, state, commit string
	git, launcher       func(...string) string
	reject              func(string, ...string)
	db                  *store.Store
}

func newProjectMemoryLaunchFixture(t *testing.T) projectMemoryLaunchFixture {
	t.Helper()
	root := t.TempDir()
	repoRoot, err := filepath.Abs("../..")
	mustSeedTerminal(t, err)
	moduleCache, err := exec.Command("go", "env", "GOMODCACHE").Output()
	mustSeedTerminal(t, err)
	state, target, home := filepath.Join(root, "state"), filepath.Join(root, "target"), filepath.Join(root, "home")
	for _, dir := range []string{state, target, home} {
		mustSeedTerminal(t, os.Mkdir(dir, 0700))
	}
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", target, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid"}, args...)...)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(path, value string) { t.Helper(); mustSeedTerminal(t, os.WriteFile(path, []byte(value), 0600)) }
	git("init", "--template=", "-b", "fixture")
	write(filepath.Join(target, "README.md"), "Ordinary project fixture\n")
	git("add", "README.md")
	git("commit", "--no-gpg-sign", "-m", "Initialize fixture")
	commit := git("rev-parse", "HEAD")
	settings := filepath.Join(root, "settings.yaml")
	raw, err := json.Marshal(map[string]any{
		"version": 1, "mode": model.AgenticMode, "projects": []string{target},
		"workers": map[string]bool{"stopped": true}, "providers": []any{}, "agents": map[string]any{},
	})
	mustSeedTerminal(t, err)
	write(settings, string(raw))
	runLauncher := func(args ...string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, filepath.Join(repoRoot, "bin", "whirlwind"), args...)
		cmd.Dir = repoRoot
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "GOMODCACHE=" + strings.TrimSpace(string(moduleCache)), "WHIRLWIND_ROOT=" + repoRoot, "WHIRLWIND_DATA_DIR=" + state, "WHIRLWIND_SETTINGS_FILE=" + settings}
		for _, key := range []string{"GOCACHE", "GOMODCACHE", "GOFLAGS"} {
			if value := os.Getenv(key); value != "" {
				cmd.Env = append(cmd.Env, key+"="+value)
			}
		}
		return cmd.CombinedOutput()
	}
	launcher := func(args ...string) string {
		t.Helper()
		out, err := runLauncher(args...)
		if err != nil {
			log, _ := os.ReadFile(filepath.Join(state, "whirlwind-supervisor.log"))
			t.Fatalf("launcher %v: %v: %s\n%s", args, err, out, log)
		}
		return string(out)
	}
	reject := func(want string, args ...string) {
		t.Helper()
		out, err := runLauncher(args...)
		if err == nil || !strings.Contains(string(out), want) {
			t.Fatalf("launcher %v: expected %q, got %v: %s", args, want, err, out)
		}
	}
	launcher("start")
	t.Cleanup(func() { launcher("stop") })
	db := openSeededTerminalStore(t, state)
	return projectMemoryLaunchFixture{root: root, state: state, commit: commit, git: git, launcher: launcher, reject: reject, db: db}
}

func (f projectMemoryLaunchFixture) verifyMemoryCommands(t *testing.T) {
	t.Helper()
	root, launcher, db, commit, git := f.root, f.launcher, f.db, f.commit, f.git
	ctx := t.Context()
	var id string
	waitOfflineFixture(t, f.state, "memory project registration", func() bool {
		projects, err := db.List(ctx, "projects")
		if err != nil || len(projects) != 1 {
			return false
		}
		id = projects[0].ID
		return true
	})
	list := func(role string) workflow.ProjectMemoryView {
		t.Helper()
		var view workflow.ProjectMemoryView
		mustSeedTerminal(t, json.Unmarshal([]byte(launcher("memory", "list", id, role)), &view))
		return view
	}
	if view := list("code"); view.Enabled || len(view.Lessons) != 0 {
		t.Fatalf("expected memory to be disabled before approval: %+v", view)
	}
	policyPath := filepath.Join(root, "reviewed-policy.yaml")
	mustSeedTerminal(t, os.WriteFile(policyPath, []byte("quality:\n  root: "+filepath.Join(root, "quality")+"\nproject_memory: true\nallowed_paths: [README.md]\nrisk_rules: [{level: low, paths: ['**']}]\nchecks: [{name: baseline, command: ['true']}]\n"), 0600))
	preview := launcher("policy", "preview", id, policyPath)
	fields := regexp.MustCompile(`Version (\d+)\nSHA256 ([a-f0-9]{64})`).FindStringSubmatch(preview)
	if len(fields) != 3 {
		t.Fatalf("read policy preview: %s", preview)
	}
	launcher("policy", "approve", id, policyPath, fields[1], fields[2])
	const planID, attemptID, verificationID = "fixture-completed-plan", "fixture-completed-code", "fixture-verification"
	task := model.ExecutionPlan{ID: planID, ProjectID: id, PlanVersion: 4, Stage: "complete", Base: commit, ReviewedCommit: commit, VerificationID: verificationID}
	mustSeedTerminal(t, db.Put(ctx, "execution_plans", planID, task, 0))
	source := model.Attempt{AttemptID: attemptID, ProjectID: id, Task: planID, PlanVersion: 4, Role: "code", Finished: true,
		Status: "complete", FinishedAt: time.Now().UTC().Format(time.RFC3339Nano), PolicyHash: fields[2], ContextCommit: commit}
	mustSeedTerminal(t, db.Put(ctx, "sessions", attemptID, source, 0))
	note := "Keep the generated fixture in a temporary directory."
	launcher("memory", "remember", id, "code", attemptID, note)
	requireMemoryLesson(t, list("code"), model.RoleLesson{Note: note, PlanID: planID, PlanVersion: 4, SourcePolicy: fields[2], SourceCommit: commit, SourceVerificationID: verificationID})
	const correction = "Remove generated fixtures after each test."
	launcher("memory", "propose", id, "code", attemptID, correction)
	before := list("code")
	if len(before.Candidates) != 1 || len(before.Lessons) != 1 || before.Candidates[0].State != model.LessonQuarantined || before.Candidates[0].Note != correction {
		t.Fatalf("proposal did not preserve the note and quarantine the correction: %+v", before)
	}
	if view := list("plan"); len(view.Lessons) != 0 || len(view.Candidates) != 0 {
		t.Fatalf("Coding memory appeared in Planner memory: %+v", view)
	}
	version := f.verifyCandidateLifecycle(t, id, attemptID, before)
	after := list("code")
	if !after.Enabled || after.Version != version || len(after.Lessons) != 1 || after.Lessons[0] != before.Lessons[0] ||
		len(after.Candidates) != 1 || after.Candidates[0] != before.Candidates[0] {
		t.Fatalf("rollback changed lesson or candidate provenance: %+v", after)
	}
	version = f.verifyCandidateEvidence(t, source, task, version)
	launcher("memory", "clear", id, "code")
	if view := list("code"); len(view.Lessons) != 0 || len(view.Candidates) != 0 || view.Version != version+1 {
		t.Fatalf("clear did not remove the note and candidate: %+v", view)
	}
	if git("status", "--porcelain") != "" || git("rev-parse", "HEAD") != commit {
		t.Fatal("supervisor changed the original checkout")
	}
	t.Log("shipped launcher fenced candidate changes and preserved Coding memory across restart")
}

func (f projectMemoryLaunchFixture) verifyCandidateEvidence(t *testing.T, source model.Attempt, task model.ExecutionPlan, version int) int {
	t.Helper()
	evidence := model.Provenance{Task: task.ID, PlanVersion: task.PlanVersion, Base: task.Base, Head: source.ContextCommit,
		PolicyHash: source.PolicyHash, VerificationID: task.VerificationID, AttemptIDs: []string{source.AttemptID}}
	const diagnostic = "synthetic verification output must stay private"
	expectedVersion := 0
	for _, test := range []struct{ status, reason string }{
		{"inconclusive", "no_candidate_evaluation"},
		{"stale", "verification_revision_mismatch"},
	} {
		record := map[string]any{"stage": "complete", "provenance": evidence, "report": map[string]any{"passed": true, "output": diagnostic}}
		mustSeedTerminal(t, f.db.Put(t.Context(), "verification", task.VerificationID, record, expectedVersion))
		f.launcher("memory", "validate", task.ProjectID, source.Role, source.AttemptID, strconv.Itoa(version))
		version++
		expectedVersion++
		raw := f.launcher("memory", "inspect", task.ProjectID, source.Role, source.AttemptID)
		var inspected struct {
			Version   int                       `json:"version"`
			Candidate model.RoleLessonCandidate `json:"candidate"`
		}
		mustSeedTerminal(t, json.Unmarshal([]byte(raw), &inspected))
		got := inspected.Candidate.Validation
		if inspected.Version != version || inspected.Candidate.State != model.LessonQuarantined || got == nil ||
			got.Status != test.status || got.Reason != test.reason || got.VerificationVersion != expectedVersion ||
			strings.Contains(raw, diagnostic) {
			t.Fatalf("unexpected assessed candidate: %s", raw)
		}
		evidence.Head = strings.Repeat("0", len(source.ContextCommit))
	}
	f.reject("version conflict", "memory", "validate", task.ProjectID, source.Role, source.AttemptID, strconv.Itoa(version-1))
	return version
}

func (f projectMemoryLaunchFixture) verifyCandidateLifecycle(t *testing.T, project, attempt string, before workflow.ProjectMemoryView) int {
	t.Helper()
	inspect := func(expected int, state string) {
		t.Helper()
		var read struct {
			Version   int                       `json:"version"`
			Candidate model.RoleLessonCandidate `json:"candidate"`
		}
		mustSeedTerminal(t, json.Unmarshal([]byte(f.launcher("memory", "inspect", project, "code", attempt)), &read))
		want := before.Candidates[0]
		want.State = state
		if read.Version != expected || read.Candidate != want {
			t.Fatalf("inspection got %+v, want version %d and candidate %+v", read, expected, want)
		}
	}
	version := before.Version
	inspect(version, model.LessonQuarantined)
	f.reject("No memory candidate", "memory", "inspect", project, "plan", attempt)
	f.reject("version conflict", "memory", "disable", project, "code", attempt, strconv.Itoa(version-1))
	f.launcher("memory", "disable", project, "code", attempt, strconv.Itoa(version))
	version++
	f.launcher("restart")
	inspect(version, model.LessonDisabled)
	f.reject("version conflict", "memory", "rollback", project, "code", attempt, strconv.Itoa(version-1))
	f.launcher("memory", "rollback", project, "code", attempt, strconv.Itoa(version))
	version++
	inspect(version, model.LessonQuarantined)
	return version
}

func requireMemoryLesson(t *testing.T, view workflow.ProjectMemoryView, want model.RoleLesson) {
	t.Helper()
	if !view.Enabled || view.Version != 1 || len(view.Lessons) != 1 {
		t.Fatalf("missing saved lesson: %+v", view)
	}
	got := view.Lessons[0]
	want.AttemptID, want.RecordedAt = got.AttemptID, got.RecordedAt
	want.SourceAttemptEvidence, want.SourcePlanEvidence = got.SourceAttemptEvidence, got.SourcePlanEvidence
	if !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(got.SourceAttemptEvidence) || !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(got.SourcePlanEvidence) {
		t.Fatalf("lesson source evidence is not SHA256 fingerprint data: attempt=%q plan=%q", got.SourceAttemptEvidence, got.SourcePlanEvidence)
	}
	if got.SourceVerificationEvidence != "" {
		t.Fatalf("missing verification record unexpectedly produced a fingerprint: %q", got.SourceVerificationEvidence)
	}
	if got != want {
		t.Fatalf("wrong source provenance: %+v", got)
	}
}
