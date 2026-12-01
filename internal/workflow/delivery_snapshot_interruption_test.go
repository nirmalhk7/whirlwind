package workflow

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDeliverySnapshotRecoversAfterStorageInterruption(t *testing.T) {
	t.Run("Git ref lock", func(t *testing.T) {
		testDeliverySnapshotRecovery(t, false)
	})
	t.Run("SQLite checkpoint write", func(t *testing.T) {
		testDeliverySnapshotRecovery(t, true)
	})
}

func testDeliverySnapshotRecovery(t *testing.T, checkpointFailure bool) {
	t.Helper()
	ctx := t.Context()
	engine, approved, project, _ := acceptedDeliveryFixture(t)
	if remotes := submissionGit(t, project.Path, "remote"); remotes != "" {
		t.Fatalf("delivery recovery fixture has Git remotes: %s", remotes)
	}
	requireWorkflowSuccess(t, engine.Step(ctx, approved.ID))
	prepared, _ := localStoredTask(t, engine, approved.ID)
	delivery := prepared.Delivery
	if delivery == nil || delivery.Stage != "prepared" {
		t.Fatalf("expected durable prepared delivery, got %+v", delivery)
	}
	ref := submissionHeads + delivery.Branch
	wantError := "create local delivery branch"
	var clearFault func()
	if checkpointFailure {
		// Preserve the failure pause while aborting only the post-Git checkpoint.
		_, err := engine.Store.DB.ExecContext(ctx, `CREATE TRIGGER interrupt_delivery_snapshot
			BEFORE UPDATE ON resources WHEN NEW.kind = 'execution_plans'
			AND json_extract(NEW.data, '$.stage') = 'submitting'
			AND json_extract(NEW.data, '$.local_delivery.stage') = 'snapshot_ready'
			BEGIN SELECT RAISE(ABORT, 'synthetic delivery checkpoint write failure'); END`)
		requireWorkflowSuccess(t, err)
		wantError = "synthetic delivery checkpoint write failure"
		clearFault = func() {
			_, err := engine.Store.DB.ExecContext(ctx, "DROP TRIGGER interrupt_delivery_snapshot")
			requireWorkflowSuccess(t, err)
		}
	} else {
		lock := submissionGit(t, project.Path, "rev-parse", "--path-format=absolute", "--git-path", ref) + ".lock"
		requireWorkflowSuccess(t, os.MkdirAll(filepath.Dir(lock), 0700))
		requireWorkflowSuccess(t, os.WriteFile(lock, nil, 0600))
		clearFault = func() { requireWorkflowSuccess(t, os.Remove(lock)) }
	}

	// Use the same leased execution and failure handler as dispatch.
	requireWorkflowSuccess(t, engine.runStep(ctx, approved.ID, engine.failOwnedStep))
	paused, version := localStoredTask(t, engine, approved.ID)
	if paused.Stage != "paused" || paused.ResumeStage != "submitting" || !strings.Contains(paused.Error, wantError) ||
		paused.Delivery == nil || paused.Delivery.Stage != "prepared" || paused.PlanDocument.ApprovedHash != approved.PlanDocument.ApprovedHash {
		t.Fatalf("expected recoverable prepared delivery after %q, got %+v", wantError, paused)
	}
	var worktrees, reflog string
	if checkpointFailure {
		assertDeliverySnapshot(t, project.Path, delivery.Worktree, ref, approved.ReviewedCommit, delivery.Tree)
		worktrees = submissionGit(t, project.Path, "worktree", "list", "--porcelain")
		reflog = submissionGit(t, project.Path, "reflog", "show", "--format=%H", ref)
		if reflog != approved.ReviewedCommit {
			t.Fatalf("expected one publication of the accepted commit, got reflog %q", reflog)
		}
	} else {
		if _, err := submissionGitRun(ctx, project.Path, "show-ref", "--verify", "--quiet", ref); err == nil {
			t.Fatal("delivery ref exists after Git rejected its update")
		}
		if _, err := os.Stat(delivery.Worktree); !os.IsNotExist(err) {
			t.Fatalf("delivery worktree exists or cannot be verified after failed ref update: %v", err)
		}
	}

	clearFault()
	engine = reopenPortableDeliveryEngine(t, ctx, engine)
	assertPortableReviewAccepted(t, ctx, engine, approved)
	requireWorkflowSuccess(t, engine.SetPlanPaused(ctx, approved.ID, version, false))
	assertCompletedPortableDelivery(t, ctx, engine, approved)
	assertDeliverySnapshot(t, project.Path, delivery.Worktree, ref, approved.ReviewedCommit, delivery.Tree)
	assertOneDeliveryNoticeEach(t, ctx, engine, approved.ID)
	if checkpointFailure && (worktrees != submissionGit(t, project.Path, "worktree", "list", "--porcelain") ||
		reflog != submissionGit(t, project.Path, "reflog", "show", "--format=%H", ref)) {
		t.Fatal("recovery rewrote the delivery ref or registered another worktree")
	}
}

func assertDeliverySnapshot(t *testing.T, source, worktree, ref, commit, tree string) {
	t.Helper()
	if got := submissionGit(t, source, gitRevParseCommand, "HEAD", ref); got != commit+"\n"+commit {
		t.Fatalf("source HEAD or delivery ref changed the accepted commit: %q", got)
	}
	if got := submissionGit(t, worktree, gitRevParseCommand, "HEAD", "HEAD^{tree}"); got != commit+"\n"+tree {
		t.Fatalf("delivery worktree differs from the accepted snapshot: %q", got)
	}
}
