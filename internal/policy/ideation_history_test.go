package policy

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestRelevantIdeationChangesMapsOnlyCurrentLinesFromCapturedPaths(t *testing.T) {
	repo, revisions := ideationHistoryFixture(t)
	changes, err := RelevantIdeationChanges(context.Background(), repo, revisions.pinned, []string{"src/feature.go"}, 20)
	if err != nil {
		t.Fatal(err)
	}
	var featureFound bool
	for _, change := range changes {
		if change.Revision == revisions.feature && strings.Contains(change.Change, "src/feature.go") {
			featureFound = true
		}
		if change.Revision == revisions.secret || change.Revision == revisions.unrelated || strings.Contains(change.Change, "HISTORICAL_SECRET_VALUE") || strings.Contains(change.Change, "HISTORY_SECRET_SUBJECT") {
			t.Fatalf("history exposed a reverted secret or unrelated path: %+v", change)
		}
	}
	if !featureFound {
		t.Fatalf("current implementation line was not mapped to its reachable revision: %+v", changes)
	}
}

func TestRelevantIdeationHistoryUsesPinnedRevisionAndHonorsLimits(t *testing.T) {
	repo, revisions := ideationHistoryFixture(t)
	commits, err := RelevantIdeationCommits(context.Background(), repo, revisions.feature, []string{"src/feature.go", "docs/unrelated.md"}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(commits) > 1 {
		t.Fatalf("history limit exceeded: %d commits", len(commits))
	}
	for _, commit := range commits {
		if commit == revisions.unrelated || commit == revisions.secret || commit != revisions.feature {
			t.Fatalf("history escaped the pinned revision/path set: %q", commit)
		}
	}
	changes, err := RelevantIdeationChanges(context.Background(), repo, revisions.feature, []string{"src/feature.go"}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) > 1 {
		t.Fatalf("change limit exceeded: %d changes", len(changes))
	}
}

type ideationHistoryRevisions struct {
	feature, secret, unrelated, pinned string
}

func ideationHistoryFixture(t *testing.T) (string, ideationHistoryRevisions) {
	t.Helper()
	repo := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		output, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, output)
		}
		return strings.TrimSpace(string(output))
	}
	commit := func(message string) string {
		t.Helper()
		git("add", "--all")
		git("-c", "user.name=Fixture", "-c", "user.email=fixture@localhost", "-c", "commit.gpgsign=false", "commit", "-m", message)
		return git("rev-parse", "HEAD")
	}
	git("init", "-b", "main")
	featurePath := filepath.Join(repo, "src", "feature.go")
	if err := os.MkdirAll(filepath.Dir(featurePath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(featurePath, []byte("package example\n"), 0600); err != nil {
		t.Fatal(err)
	}
	commit("initial source")
	if err := os.WriteFile(featurePath, []byte("package example\n\nfunc KeptFeature() string { return \"safe\" }\n"), 0600); err != nil {
		t.Fatal(err)
	}
	revisions := ideationHistoryRevisions{feature: commit("Add kept feature")}
	if err := os.WriteFile(featurePath, []byte("package example\n\nfunc KeptFeature() string { return \"safe\" }\nconst RemovedSecret = \"HISTORICAL_SECRET_VALUE\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	revisions.secret = commit("HISTORY_SECRET_SUBJECT")
	unrelatedPath := filepath.Join(repo, "docs", "unrelated.md")
	if err := os.MkdirAll(filepath.Dir(unrelatedPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(unrelatedPath, []byte("unrelated history\n"), 0600); err != nil {
		t.Fatal(err)
	}
	revisions.unrelated = commit("Unrelated path")
	if err := os.WriteFile(featurePath, []byte("package example\n\nfunc KeptFeature() string { return \"safe\" }\n"), 0600); err != nil {
		t.Fatal(err)
	}
	revisions.pinned = commit("Remove secret line")
	return repo, revisions
}
