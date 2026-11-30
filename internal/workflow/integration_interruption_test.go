package workflow

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"whirlwind/internal/model"
	"whirlwind/internal/provider"
	"whirlwind/internal/store"
)

func TestIntegrationCheckpointWriteInterruptedAfterGitCommit(t *testing.T) {
	for _, scenario := range []string{"exact result", "different tree"} {
		t.Run(scenario, func(t *testing.T) {
			assertInterruptedIntegrationRecovery(t, scenario == "different tree")
		})
	}
}

func assertInterruptedIntegrationRecovery(t *testing.T, differentTree bool) {
	t.Helper()
	ctx := t.Context()
	engine, plan, _, ready := prepareUnitCheckpointFixture(t, ctx)
	unit := plan.Plan.Units[ready[1]]
	// Interrupt the first pick of the second unit. The integration parent
	// already contains the first unit's work and differs from the source parent.
	commits := strings.Fields(submissionGit(t, unit.Worktree, "rev-list", "--reverse", unit.Base+".."+unit.Commit))
	if len(commits) == 0 {
		t.Fatal("fixture produced no unit commits")
	}
	source := commits[0]
	key := integrationCheckpointID(plan, unit.ID, source)

	// Abort only the result update. The earlier intent insert and actual
	// cherry-pick still execute through the leased workflow entry point.
	_, err := engine.Store.DB.ExecContext(ctx, `CREATE TRIGGER interrupt_integration_result
		BEFORE UPDATE ON resources WHEN NEW.kind = 'checkpoints' AND NEW.id LIKE 'integration:%:b:%'
		BEGIN SELECT RAISE(ABORT, 'synthetic integration result write failure'); END`)
	requireWorkflowSuccess(t, err)
	if err := engine.Step(ctx, plan.ID); err == nil || !strings.Contains(err.Error(), "synthetic integration result write failure") {
		t.Fatalf("expected interrupted result write, got %v", err)
	}
	record, err := engine.Store.Get(ctx, "checkpoints", key)
	requireWorkflowSuccess(t, err)
	intent, err := store.Decode[integrationCheckpoint](record)
	requireWorkflowSuccess(t, err)
	head := submissionGit(t, plan.Worktree, gitRevParseCommand, "HEAD")
	if intent.Commit != "" || intent.Source != source || intent.Parent == unit.Base ||
		submissionGit(t, plan.Worktree, gitRevParseCommand, head+"^") != intent.Parent {
		t.Fatalf("interruption missed ref/receipt boundary: HEAD=%s intent=%+v", head, intent)
	}

	_, err = engine.Store.DB.ExecContext(ctx, "DROP TRIGGER interrupt_integration_result")
	requireWorkflowSuccess(t, err)
	engine = reopenPortableDeliveryEngine(t, ctx, engine)
	engine.Adapter = func(model.Provider) provider.Adapter {
		t.Error("recovery unexpectedly relaunched a completed Coding unit")
		return unitAgent{}
	}
	if differentTree {
		// Model an operator amend in the synthetic worktree. It retains the
		// normal pick message and parent while changing the resulting tree.
		requireWorkflowSuccess(t, os.WriteFile(filepath.Join(plan.Worktree, "b-one.txt"), []byte("operator edit\n"), 0600))
		submissionGit(t, plan.Worktree, "add", "b-one.txt")
		submissionGit(t, plan.Worktree, "commit", "--amend", "--no-edit")
		head = submissionGit(t, plan.Worktree, gitRevParseCommand, "HEAD")
	}

	// Stop at verification admission so this runs on Linux without a
	// native check runtime and cannot launch a live validator.
	_, err = engine.Store.DB.ExecContext(ctx, `CREATE TRIGGER stop_before_verification
		BEFORE INSERT ON resources WHEN NEW.kind = 'verification'
		BEGIN SELECT RAISE(ABORT, 'synthetic stop before verification'); END`)
	requireWorkflowSuccess(t, err)
	requireWorkflowSuccess(t, engine.runStep(ctx, plan.ID, engine.failOwnedStep))
	saved, _ := localStoredTask(t, engine, plan.ID)
	recovered, readErr := engine.Store.Get(ctx, "checkpoints", key)
	requireWorkflowSuccess(t, readErr)
	result, readErr := store.Decode[integrationCheckpoint](recovered)
	requireWorkflowSuccess(t, readErr)
	if saved.PlanDocument.ApprovedHash != plan.PlanDocument.ApprovedHash {
		t.Fatal("recovery changed the approved document")
	}
	if differentTree {
		if saved.Stage != "paused" || saved.ResumeStage != "coding" ||
			!strings.Contains(saved.Error, "integration result tree differs") || result.Commit != "" || recovered.Version != record.Version {
			t.Fatalf("ambiguous integration accepted: stage=%s error=%q result=%+v", saved.Stage, saved.Error, result)
		}
		if got := submissionGit(t, plan.Worktree, gitRevParseCommand, "HEAD"); got != head {
			t.Fatalf("recovery rewrote operator's commit: %s => %s", head, got)
		}
		return
	}

	if result.Commit != head || recovered.Version != record.Version+1 || saved.ChecksPassed ||
		!strings.Contains(saved.Error, "synthetic stop before verification") {
		t.Fatalf("exact result not reconciled: stage=%s error=%q result=%+v", saved.Stage, saved.Error, result)
	}
	checkpoints, err := engine.Store.List(ctx, "checkpoints")
	requireWorkflowSuccess(t, err)
	var integrated []string
	for _, checkpoint := range checkpoints {
		if strings.HasPrefix(checkpoint.ID, "integration:") {
			entry, err := store.Decode[integrationCheckpoint](checkpoint)
			requireWorkflowSuccess(t, err)
			integrated = append(integrated, entry.Commit)
		}
	}
	history := strings.Fields(submissionGit(t, plan.Worktree, "rev-list", plan.Base+"..HEAD"))
	if len(integrated) != len(history) {
		t.Fatalf("expected one integration receipt per new commit: receipts=%v history=%v", integrated, history)
	}
	for _, commit := range history {
		if !slices.Contains(integrated, commit) {
			t.Fatalf("Git history contains a commit without an integration receipt: %s", commit)
		}
	}
	for _, index := range ready {
		unit := plan.Plan.Units[index]
		record, err := engine.Store.Get(ctx, "units", unitKey(plan.ID, plan.PlanVersion, unit.ID))
		requireWorkflowSuccess(t, err)
		current, err := store.Decode[model.Unit](record)
		requireWorkflowSuccess(t, err)
		if current.Stage != "integrated" || current.Commit != unit.Commit {
			t.Fatalf("recovery lost completed unit work: %+v", current)
		}
	}
}
