package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"whirlwind/internal/github"
)

func TestCodingWorkspaceUsesConfiguredOriginBranch(t *testing.T) {
	e, task, repo := testEngine(t)
	ctx := t.Context()
	project, err := e.Project(ctx, task.ProjectID)
	requireWorkflowSuccess(t, err)
	project.DefaultBranch = "feature"
	requireWorkflowSuccess(t, json.Unmarshal([]byte(`{"base_branch":"main"}`), &project))

	previousMain := submissionGit(t, repo, "rev-parse", "HEAD")
	submissionGit(t, repo, "branch", "feature", previousMain)
	submissionGit(t, repo, "remote", "add", "origin", repo)
	submissionGit(t, repo, "update-ref", "refs/remotes/origin/main", previousMain)
	submissionGit(t, repo, "commit", "--allow-empty", "-m", "Advance remote main")
	remoteMain := submissionGit(t, repo, "rev-parse", "HEAD")
	submissionGit(t, repo, "switch", "feature")

	requireWorkflowSuccess(t, e.prepareWorkspace(ctx, project, &task))
	if task.Base != remoteMain || submissionGit(t, task.Worktree, "rev-parse", "HEAD") != remoteMain {
		t.Fatalf("Coding started at %s, want fetched origin/main %s", task.Base, remoteMain)
	}
	if got := submissionGit(t, repo, "rev-parse", "HEAD"); got != previousMain {
		t.Fatalf("Coding moved the user's checkout to %s", got)
	}
}

// A transient fetch must not prevent discovery from resolving the remote base.
func TestDiscoveryBaseRecoversInterruptedFetch(t *testing.T) {
	e, task, repo := testEngine(t)
	ctx := context.Background()
	p, _ := e.Project(ctx, task.ProjectID)
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	if b, err := exec.Command(realGit, "-C", repo, "remote", "add", "origin", repo).CombinedOutput(); err != nil {
		t.Fatalf("remote: %s %v", b, err)
	}
	dir := t.TempDir()
	state := filepath.Join(dir, "attempt")
	script := fmt.Sprintf("#!/bin/sh\nif [ \"$1\" = fetch ] && [ ! -f \"$FETCH_STATE\" ]; then touch \"$FETCH_STATE\"; echo 'Connection reset by 172.182.252.133 port 22' >&2; exit 128; fi\nexec %q \"$@\"\n", realGit)
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("FETCH_STATE", state)
	p.DefaultBranch = "main"
	commit, err := e.base(ctx, p)
	if err != nil || len(strings.TrimSpace(commit)) != 40 {
		t.Fatalf("fetch failed to recover: %q %v", commit, err)
	}
}

func TestBaseUsesLocalDefaultBranchWhenOriginIsAbsent(t *testing.T) {
	e, task, repo := testEngine(t)
	ctx := context.Background()
	project, err := e.Project(ctx, task.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	branch := submissionGit(t, repo, gitRevParseCommand, "--abbrev-ref", "HEAD")
	commit := submissionGit(t, repo, gitRevParseCommand, "HEAD")
	if _, err := github.Run(ctx, repo, "git", "remote", "add", "upstream", filepath.Join(t.TempDir(), "missing-remote")); err != nil {
		t.Fatal(err)
	}
	project.DefaultBranch = branch
	base, err := e.base(ctx, project)
	if err != nil {
		t.Fatalf("local repository base required nonexistent origin fetch: %v", err)
	}
	if base != commit {
		t.Fatalf("resolved base %s, want local branch commit %s", base, commit)
	}
}

func TestPlanningWorktreeKeepsOriginalBaseAfterDefaultBranchAdvances(t *testing.T) {
	e, task, repo := testEngine(t)
	ctx := context.Background()
	project, err := e.Project(ctx, task.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	branch := submissionGit(t, repo, gitRevParseCommand, "--abbrev-ref", "HEAD")
	project.DefaultBranch = branch
	step := &taskStep{Engine: e, ctx: ctx, project: project, task: task}
	path, err := step.planningWorktree()
	if err != nil {
		t.Fatal(err)
	}
	originalBase := submissionGit(t, path, gitRevParseCommand, "HEAD")
	if err := os.WriteFile(filepath.Join(repo, "advanced-default.txt"), []byte("new default branch state\n"), 0600); err != nil {
		t.Fatal(err)
	}
	submissionGit(t, repo, "add", "advanced-default.txt")
	submissionGit(t, repo, "commit", "-m", "advance local default branch")
	pathAfterRestart, err := step.planningWorktree()
	if err != nil {
		t.Fatalf("retry followed the advanced default branch instead of the original planning snapshot: %v", err)
	}
	if pathAfterRestart != path || submissionGit(t, pathAfterRestart, gitRevParseCommand, "HEAD") != originalBase {
		t.Fatalf("planning snapshot changed after default branch advanced: path=%s original=%s current=%s", pathAfterRestart, originalBase, submissionGit(t, pathAfterRestart, gitRevParseCommand, "HEAD"))
	}
}
