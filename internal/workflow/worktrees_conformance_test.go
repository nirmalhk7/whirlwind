package workflow

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"whirlwind/internal/github"
	"whirlwind/internal/model"
)

func TestProjectWorktreesUseTheSupervisorStateDirectory(t *testing.T) {
	e, task, repo := testEngine(t)
	ctx := t.Context()
	project, err := e.Project(ctx, task.ProjectID)
	requireWorkflowSuccess(t, err)
	root := filepath.Join(e.Root, "worktrees", project.ID)
	base := submissionGit(t, repo, "rev-parse", "HEAD")

	requireWorkflowSuccess(t, e.prepareWorkspace(ctx, project, &task))
	t.Run("coding", func(t *testing.T) {
		want, err := canonicalPath(filepath.Join(root, task.ID, "v1", "shared"))
		requireWorkflowSuccess(t, err)
		if task.Worktree != want {
			t.Errorf("Coding worktree = %s, want %s", task.Worktree, want)
		}
	})

	step := &taskStep{Engine: e, ctx: ctx, project: project, task: task}
	planning, err := step.planningWorktree()
	requireWorkflowSuccess(t, err)
	t.Run("planning", func(t *testing.T) {
		want := filepath.Join(root, "planning", task.ID, "v1")
		if planning != want {
			t.Errorf("Planning worktree = %s, want %s", planning, want)
		}
	})

	ideation, cleanup, err := e.ideationWorktree(ctx, project, base, "run", "ideate", 1)
	requireWorkflowSuccess(t, err)
	defer cleanup()
	t.Run("ideation", func(t *testing.T) {
		want := filepath.Join(root, "ideation", "run", "ideate-01")
		if ideation != want {
			t.Errorf("Ideation worktree = %s, want %s", ideation, want)
		}
	})
}

func TestCodingAndDeliveryUseConfiguredGitIdentity(t *testing.T) {
	for _, key := range []string{"GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL", "EMAIL"} {
		t.Setenv(key, "")
		requireWorkflowSuccess(t, os.Unsetenv(key))
	}
	global := filepath.Join(t.TempDir(), "gitconfig")
	requireWorkflowSuccess(t, os.WriteFile(global, []byte("[user]\nname = Global Contributor\nemail = global@example.invalid\n"), 0600))
	t.Setenv("GIT_CONFIG_GLOBAL", global)

	repo := newSubmissionRepository(t)
	ctx := t.Context()
	engine := &Engine{}
	requireWorkflowSuccess(t, engine.worktree(ctx, repo.source, repo.target, "codex/identity", repo.base))
	project := model.Project{Policy: model.Policy{AllowedPaths: []string{"**"}}}
	for _, name := range []string{"local.txt", "global.txt"} {
		if name == "global.txt" {
			submissionGit(t, repo.source, "config", "--local", "--unset", "user.name")
			submissionGit(t, repo.source, "config", "--local", "--unset", "user.email")
		}
		requireWorkflowSuccess(t, os.WriteFile(filepath.Join(repo.target, name), []byte(name), 0600))
		requireWorkflowSuccess(t, engine.commit(ctx, project, repo.target, name))
	}

	head := submissionGit(t, repo.target, "rev-parse", "HEAD")
	tree := submissionGit(t, repo.target, "rev-parse", "HEAD^{tree}")
	delivery, err := createFinalizationCommit(ctx, repo.target, model.LocalFinalization{
		Base: repo.base, ReviewedCommit: head, Tree: tree, PlanID: "plan", PlanVersion: 1,
	})
	requireWorkflowSuccess(t, err)
	const want = "Test <test@localhost> / Test <test@localhost>\nGlobal Contributor <global@example.invalid> / Global Contributor <global@example.invalid>"
	for _, commit := range []string{head, delivery} {
		got := submissionGit(t, repo.target, "log", "--reverse", "--format=%an <%ae> / %cn <%ce>", repo.base+".."+commit)
		if got != want {
			t.Errorf("Git identities at %s = %q, want %q", commit, got, want)
		}
	}
}

func TestWorktreeRejectsExistingForeignRepositoryWithoutChangingIt(t *testing.T) {
	repo := newSubmissionRepository(t)
	foreign := repo.target
	if err := os.Mkdir(foreign, 0700); err != nil {
		t.Fatal(err)
	}
	submissionGit(t, foreign, "init")
	submissionGit(t, foreign, "config", "user.name", "Foreign")
	submissionGit(t, foreign, "config", "user.email", "foreign@localhost")
	marker := filepath.Join(foreign, "user-data.txt")
	if err := os.WriteFile(marker, []byte("preserve this work\n"), 0600); err != nil {
		t.Fatal(err)
	}
	submissionGit(t, foreign, "add", "user-data.txt")
	submissionGit(t, foreign, "commit", "-m", "foreign user work")
	before := submissionGit(t, foreign, "rev-parse", "HEAD")
	err := (&Engine{}).worktree(context.Background(), repo.source, foreign, "codex/reuse", repo.base)
	if err == nil {
		t.Fatal("foreign repository was accepted as the planned worktree")
	}
	if after := submissionGit(t, foreign, "rev-parse", "HEAD"); after != before {
		t.Fatalf("foreign worktree history changed from %s to %s", before, after)
	}
	if contents, err := os.ReadFile(marker); err != nil || string(contents) != "preserve this work\n" {
		t.Fatalf("foreign user data was changed: %q err=%v", contents, err)
	}
	if _, err := github.Run(context.Background(), foreign, "git", "status", "--porcelain"); err != nil {
		t.Fatal(err)
	}
}

func TestWorktreeReusesOnlyMatchingOwnedBranchAndPreservesDirtyFiles(t *testing.T) {
	repo := newSubmissionRepository(t)
	branch := "codex/reuse"
	if _, err := github.Run(context.Background(), repo.source, "git", "worktree", "add", "-b", branch, repo.target, repo.base); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(repo.target, "user-draft.txt")
	if err := os.WriteFile(marker, []byte("keep this draft\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := (&Engine{}).worktree(context.Background(), repo.source, repo.target, branch, repo.base); err != nil {
		t.Fatalf("matching owned worktree was not reused: %v", err)
	}
	if contents, err := os.ReadFile(marker); err != nil || string(contents) != "keep this draft\n" {
		t.Fatalf("dirty user work was changed during reuse: %q err=%v", contents, err)
	}
}
