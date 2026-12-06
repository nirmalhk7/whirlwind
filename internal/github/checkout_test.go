package github

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCheckoutRootRequiresWorkingTreeRoot(t *testing.T) {
	ctx := t.Context()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(dir, "repo")
	worktree := filepath.Join(dir, "linked")
	bare := filepath.Join(dir, "bare")
	nested := filepath.Join(repo, "nested")
	run := func(cwd string, args ...string) {
		t.Helper()
		if _, err := Run(ctx, cwd, "git", args...); err != nil {
			t.Fatal(err)
		}
	}
	run(dir, "init", repo)
	run(repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--allow-empty", "--no-gpg-sign", "-m", "fixture")
	run(repo, "worktree", "add", "--detach", worktree)
	run(dir, "init", "--bare", bare)
	if err := os.Mkdir(nested, 0700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(dir, "alias")
	if err := os.Symlink(worktree, alias); err != nil {
		t.Fatal(err)
	}
	broken := filepath.Join(dir, "broken")
	if err := os.MkdirAll(filepath.Join(broken, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ path, want string }{
		{repo, repo}, {worktree, worktree}, {alias, worktree}, {nested, ""}, {bare, ""}, {broken, ""}, {filepath.Join(dir, "missing"), ""},
	} {
		got, err := CheckoutRoot(ctx, tc.path)
		if tc.want == "" && err == nil || tc.want != "" && (err != nil || got != tc.want) {
			t.Errorf("CheckoutRoot(%q) = %q, %v; expected root %q", tc.path, got, err, tc.want)
		}
	}
	t.Setenv("GIT_DIR", filepath.Join(repo, ".git"))
	t.Setenv("GIT_WORK_TREE", broken)
	if _, err := CheckoutRoot(ctx, broken); err == nil {
		t.Error("inherited Git overrides made a non-checkout eligible")
	}
}
