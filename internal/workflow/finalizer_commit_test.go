package workflow

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"whirlwind/internal/model"
)

func TestFinalizerWritesGroupedCommitsWithoutChangingSourceRefs(t *testing.T) {
	_, _, repo := testEngine(t)
	ctx := t.Context()
	base := submissionGit(t, repo, "rev-parse", "HEAD")
	for _, group := range []struct{ file, subject string }{
		{"schema.txt", "Add schema"},
		{"output.txt", "Use schema"},
	} {
		requireWorkflowSuccess(t, os.WriteFile(filepath.Join(repo, group.file), []byte(group.subject), 0600))
		submissionGit(t, repo, "add", group.file)
		submissionGit(t, repo, "commit", "-m", group.subject)
	}
	head := submissionGit(t, repo, "rev-parse", "HEAD")
	tree := submissionGit(t, repo, "rev-parse", "HEAD^{tree}")
	refs := submissionGit(t, repo, "show-ref", "--heads")
	intent := model.LocalFinalization{Base: base, ReviewedCommit: head, Tree: tree,
		PlanID: "plan", PlanVersion: 1, DocumentHash: "approved-hash",
		VerificationID: "verification", ReviewID: "review"}
	commit, err := createFinalizationCommit(ctx, repo, intent)
	requireWorkflowSuccess(t, err)
	retry, err := createFinalizationCommit(ctx, repo, intent)
	requireWorkflowSuccess(t, err)
	if commit != retry || commit == head {
		t.Fatalf("finalization must create the same new commit on retry: accepted=%s first=%s retry=%s", head, commit, retry)
	}
	if got := submissionGit(t, repo, "log", "--reverse", "--format=%s", base+".."+commit); got != "Add schema\nUse schema" {
		t.Fatalf("delivery did not preserve logical groups: %q", got)
	}
	for _, suffix := range []string{"", "^"} {
		snapshot := submissionGit(t, repo, "rev-parse", head+suffix)
		message := submissionGit(t, repo, "show", "-s", "--format=%B", commit+suffix)
		if line := "Checkpoint: " + snapshot; !strings.Contains("\n"+message+"\n", "\n"+line+"\n") {
			t.Errorf("delivery commit is missing %q: %s", line, message)
		}
	}
	if message := submissionGit(t, repo, "show", "-s", "--format=%B", commit); !strings.Contains(message, "Approved-Document: approved-hash") {
		t.Fatalf("missing approval binding: %q", message)
	}
	if submissionGit(t, repo, "rev-parse", commit+"^{tree}") != tree ||
		submissionGit(t, repo, "rev-parse", "HEAD") != head ||
		submissionGit(t, repo, "show-ref", "--heads") != refs {
		t.Fatal("delivery altered the accepted tree or existing branch refs")
	}
}
