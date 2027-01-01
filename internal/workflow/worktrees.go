package workflow

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"whirlwind/internal/github"
	"whirlwind/internal/model"
	"whirlwind/internal/policy"
	"whirlwind/internal/store"
)

const gitRevParseCommand = "rev-parse"

func (e *Engine) projectWorktreeRoot(project model.Project) string {
	id := project.ID
	if !model.ValidProjectID(id) {
		id = model.ProjectID(project.Path)
	}
	return filepath.Join(e.Root, "worktrees", id)
}

// claimWorkspaceTag binds CRC32-named Git resources to one durable plan before
// creating them. A colliding plan must never reopen the first plan's checkout.
func (e *Engine) claimWorkspaceTag(ctx context.Context, plan model.ExecutionPlan) (string, error) {
	tag := model.IdeaCRC32(plan.IdeaID)
	if tag == "" {
		return safe(plan.ID), nil
	}
	const kind = "workspace_tags"
	ctx = store.Unstaged(ctx)
	err := e.Store.Put(ctx, kind, tag, plan.ID, 0)
	if err == nil {
		return tag, nil
	}
	if !errors.Is(err, store.ErrConflict) {
		return "", err
	}
	record, err := e.Store.Get(ctx, kind, tag)
	if err != nil {
		return "", err
	}
	owner, err := store.Decode[string](record)
	if err != nil {
		return "", err
	}
	if owner != plan.ID {
		return "", fmt.Errorf("ambiguous idea CRC32 %s: another plan owns the workspace name", tag)
	}
	return tag, nil
}

// safe strips unsafe characters from generated path/branch identifiers and substitutes a random ID if nothing remains.
func safe(id string) string {
	var b strings.Builder
	for _, c := range id {
		if safeRune(c) {
			b.WriteRune(c)
		}
	}
	s := b.String()
	if s == "" {
		s = store.ID()
	}
	return s
}

// worktree serializes Git worktree creation and reuses an existing worktree path.
func (e *Engine) worktree(ctx context.Context, repo, path, branch, base string) error {
	e.gitMu.Lock()
	defer e.gitMu.Unlock()
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return fmt.Errorf("existing worktree path is not a directory owned by this repository: %s", path)
		}
		return validateExistingWorktree(ctx, repo, path, branch, base)
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	_, err := codingGit(ctx, repo, "worktree", "add", "-b", branch, path, base)
	return err
}

func validateExistingWorktree(ctx context.Context, repo, path, branch, base string) error {
	top, err := github.Run(ctx, path, "git", gitRevParseCommand, "--show-toplevel")
	if err != nil {
		return fmt.Errorf("existing worktree is not a Git worktree: %w", err)
	}
	wantTop, err := canonicalPath(path)
	if err != nil {
		return err
	}
	actualTop, err := canonicalPath(top)
	if err != nil || actualTop != wantTop {
		return fmt.Errorf("existing worktree root does not match requested path: %s", path)
	}
	wantCommon, err := gitCommonDirectory(ctx, repo)
	if err != nil {
		return err
	}
	actualCommon, err := gitCommonDirectory(ctx, path)
	if err != nil || actualCommon != wantCommon {
		return fmt.Errorf("existing worktree belongs to another repository: %s", path)
	}
	actualBranch, err := github.Run(ctx, path, "git", "symbolic-ref", "--short", "-q", "HEAD")
	if err != nil || actualBranch != branch {
		return fmt.Errorf("existing worktree branch does not match requested branch %q: %s", branch, path)
	}
	if _, err := github.Run(ctx, path, "git", "merge-base", "--is-ancestor", base, "HEAD"); err != nil {
		return fmt.Errorf("existing worktree history does not contain requested base %s: %w", base, err)
	}
	registered, err := registeredWorktree(ctx, repo, wantTop, branch)
	if err != nil {
		return err
	}
	if !registered {
		return fmt.Errorf("existing path is not registered as the requested repository worktree: %s", path)
	}
	return nil
}

func canonicalPath(path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(absolute)
}

func registeredWorktree(ctx context.Context, repo, target, branch string) (bool, error) {
	list, err := github.Run(ctx, repo, "git", "worktree", "list", "--porcelain")
	if err != nil {
		return false, err
	}
	for _, entry := range strings.Split(list, "\n\n") {
		lines := strings.Split(entry, "\n")
		registeredPath, registeredBranch := "", ""
		for _, line := range lines {
			if strings.HasPrefix(line, "worktree ") {
				registeredPath = strings.TrimPrefix(line, "worktree ")
			}
			if strings.HasPrefix(line, "branch ") {
				registeredBranch = strings.TrimPrefix(line, "branch ")
			}
		}
		canonical, canonicalErr := canonicalPath(registeredPath)
		if canonicalErr == nil && canonical == target && registeredBranch == "refs/heads/"+branch {
			return true, nil
		}
	}
	return false, nil
}

// commit validates changed paths and records nonempty diffs using the worktree's Git identity.
func (e *Engine) commit(ctx context.Context, p model.Project, path, message string) error {
	files, err := codingChangedPaths(ctx, path)
	if err != nil {
		return err
	}
	if err := validateCodingPaths(p.Policy, files); err != nil {
		return err
	}
	if len(files) == 0 {
		return nil
	}
	if _, err = codingGit(ctx, path, append([]string{"add", "--all", "--"}, files...)...); err != nil {
		return err
	}
	diff, err := github.Run(ctx, path, "git", "diff", "--cached", "--name-only")
	if err != nil || diff == "" {
		return err
	}
	_, err = codingGit(ctx, path, "commit", "-m", message)
	return err
}

func codingGit(ctx context.Context, cwd string, args ...string) (string, error) {
	return submissionGitRun(ctx, cwd, append([]string{
		"-c", brokerNoHooksArgument, "-c", "commit.gpgsign=false", "-c", "core.editor=true",
	}, args...)...)
}

func codingChangedPaths(ctx context.Context, cwd string) ([]string, error) {
	status, err := codingGit(ctx, cwd, "status", "--porcelain=v1", "-z", "--no-renames", "--untracked-files=all")
	if err != nil {
		return nil, err
	}
	var paths []string
	for entry := range strings.SplitSeq(strings.TrimSuffix(status, "\x00"), "\x00") {
		if len(entry) >= 4 {
			paths = append(paths, entry[3:])
		}
	}
	return paths, nil
}

func validateCodingPaths(scope model.Policy, paths []string) error {
	for _, path := range paths {
		if !policy.AllowedPath(scope, path) {
			return fmt.Errorf("out-of-scope file: %s", path)
		}
	}
	return nil
}

// base resolves the operator's base branch or the repository's recorded default.
func (e *Engine) base(ctx context.Context, p model.Project) (string, error) {
	branch := p.DefaultBranch
	if p.BaseBranch != "" {
		branch = p.BaseBranch
		if _, err := github.Run(ctx, p.Path, "git", "check-ref-format", "refs/heads/"+branch); err != nil {
			return "", fmt.Errorf("invalid base branch %q: %w", branch, err)
		}
	}
	if branch == "" {
		return github.Run(ctx, p.Path, "git", gitRevParseCommand, "HEAD")
	}
	remotes, err := github.Run(ctx, p.Path, "git", "remote")
	if err != nil {
		return "", err
	}
	hasOrigin := false
	for _, remote := range strings.Fields(remotes) {
		if remote == "origin" {
			hasOrigin = true
			break
		}
	}
	if !hasOrigin {
		ref := "refs/heads/" + branch + "^{commit}"
		commit, err := github.Run(ctx, p.Path, "git", gitRevParseCommand, "--verify", ref)
		if err != nil {
			return "", fmt.Errorf("local base branch %q is unavailable and no origin remote is configured: %w", branch, err)
		}
		return commit, nil
	}
	e.gitMu.Lock()
	defer e.gitMu.Unlock()
	trackingRef := "refs/remotes/origin/" + branch
	if _, err := github.Read(ctx, p.Path, "git", "fetch", "--no-tags", "origin", "+refs/heads/"+branch+":"+trackingRef); err != nil {
		return "", err
	}
	return github.Run(ctx, p.Path, "git", gitRevParseCommand, trackingRef)
}

func safeRune(c rune) bool {
	switch {
	case c == '-' || c == '_':
		return true
	case c >= 'a' && c <= 'z':
		return true
	case c >= 'A' && c <= 'Z':
		return true
	}
	return c >= '0' && c <= '9'
}
