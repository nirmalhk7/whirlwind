package workflow

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

type finalizationInterruption struct {
	engine   *Engine
	plan     model.ExecutionPlan
	record   model.Record
	intent   model.LocalFinalization
	source   string
	worktree string
	ref      string
	key      string
}

func newFinalizationInterruption(t *testing.T) finalizationInterruption {
	t.Helper()
	ctx := t.Context()
	e, plan, project, _ := acceptedDeliveryFixture(t)
	settings, err := e.Store.Get(ctx, "settings", "global")
	requireWorkflowSuccess(t, err)
	config := e.settings(ctx)
	config.DiskStopGiB, config.DiskResumeGiB = 1, 2
	requireWorkflowSuccess(t, e.Store.Put(ctx, "settings", "global", config, settings.Version))
	requireWorkflowSuccess(t, e.Step(ctx, plan.ID))
	plan, version := localStoredTask(t, e, plan.ID)
	requireWorkflowSuccess(t, prepareScopedDeliveryWorktree(ctx, plan.Delivery))
	plan.Delivery.Stage = "snapshot_ready"
	requireWorkflowSuccess(t, e.Store.Put(ctx, "execution_plans", plan.ID, plan, version))
	record, err := e.Store.Get(ctx, "execution_plans", plan.ID)
	requireWorkflowSuccess(t, err)
	source, err := submissionPath(project.Path)
	requireWorkflowSuccess(t, err)
	delivery, err := submissionPath(plan.Delivery.Worktree)
	requireWorkflowSuccess(t, err)
	intent, err := prepareFinalizationIntent(ctx, source, plan)
	requireWorkflowSuccess(t, err)
	key := finalizationKey(plan)
	requireWorkflowSuccess(t, e.Store.Put(ctx, "finalization_intents", key, intent, 0))
	return finalizationInterruption{engine: e, plan: plan, record: record, intent: intent,
		source: source, worktree: delivery, ref: submissionHeads + intent.Branch, key: key}
}

func (f finalizationInterruption) publish(t *testing.T, ctx context.Context, id string, generation int, expires, deadline time.Time) error {
	t.Helper()
	database := f.engine.Store
	owner := f.engine.Owner()
	attempt := model.Attempt{
		AttemptID: id, ExecutionID: id, ExecutionGeneration: generation, Owner: owner, Status: "running",
		Task: f.plan.ID, ProjectID: f.plan.ProjectID, PlanVersion: f.plan.PlanVersion,
		Role: "finalizer", Purpose: "local_finalization",
		LeaseExpiresAt: expires.Format(time.RFC3339Nano), DeadlineAt: deadline.Format(time.RFC3339Nano),
	}
	requireWorkflowSuccess(t, database.Put(ctx, "sessions", id, attempt, 0))
	record, err := database.Get(ctx, "sessions", id)
	requireWorkflowSuccess(t, err)
	leaseKey := "task:" + f.plan.ID
	lease, err := database.Claim(ctx, leaseKey, owner, time.Minute)
	requireWorkflowSuccess(t, err)
	defer func() { requireWorkflowSuccess(t, database.Release(ctx, leaseKey, owner, lease.Fence)) }()
	ctx = store.WithLeaseFence(ctx, leaseKey, lease)
	return database.CommitLocalDelivery(ctx, f.record, record, store.LocalDeliveryOwner{Owner: owner, Generation: generation},
		f.key, f.intent, func() error {
			return publishFinalizationReference(ctx, f.source, f.worktree, f.intent)
		})
}

func (f finalizationInterruption) assertNoReceipt(t *testing.T) {
	t.Helper()
	if _, err := f.engine.Store.Get(t.Context(), "finalizations", f.key); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected no durable delivery receipt, got %v", err)
	}
	record, err := f.engine.Store.Get(t.Context(), "finalization_intents", f.key)
	requireWorkflowSuccess(t, err)
	intent, err := store.Decode[model.LocalFinalization](record)
	requireWorkflowSuccess(t, err)
	if intent != f.intent || record.Version != 1 {
		t.Fatalf("retry changed pinned finalization intent: %+v", intent)
	}
}

func TestLocalFinalizationRecoveryAfterReceiptWriteFailure(t *testing.T) {
	for _, scenario := range []string{"exact ref", "same tree at different commit", "revised plan"} {
		t.Run(scenario, func(t *testing.T) { assertLocalFinalizationRecovery(t, scenario) })
	}
}

func assertLocalFinalizationRecovery(t *testing.T, scenario string) {
	t.Helper()
	ctx := t.Context()
	f := newFinalizationInterruption(t)
	database := f.engine.Store
	_, err := database.DB.ExecContext(ctx, `CREATE TRIGGER interrupt_finalization_receipt
		BEFORE INSERT ON resources WHEN NEW.kind = 'finalizations'
		BEGIN SELECT RAISE(ABORT, 'synthetic delivery receipt write failure'); END`)
	requireWorkflowSuccess(t, err)
	future := time.Now().Add(time.Minute)
	err = f.publish(t, ctx, "initial-finalizer", 1, future, future)
	if err == nil || !strings.Contains(err.Error(), "synthetic delivery receipt write failure") {
		t.Fatalf("expected receipt write failure after ref publication, got %v", err)
	}
	f.assertNoReceipt(t)
	if got := submissionGit(t, f.source, gitRevParseCommand, f.ref); got != f.intent.Commit {
		t.Fatalf("interruption missed publication: got %s want %s", got, f.intent.Commit)
	}

	_, err = database.DB.ExecContext(ctx, "DROP TRIGGER interrupt_finalization_receipt")
	requireWorkflowSuccess(t, err)
	f.engine = reopenPortableDeliveryEngine(t, ctx, f.engine)
	if scenario == "same tree at different commit" {
		submissionGit(t, f.source, "update-ref", f.ref, f.intent.ReviewedCommit, f.intent.Commit)
	}
	if scenario == "revised plan" {
		revised, version := localStoredTask(t, f.engine, f.plan.ID)
		revised.PlanVersion++
		requireWorkflowSuccess(t, f.engine.Store.Put(ctx, "execution_plans", revised.ID, revised, version))
	}
	refs := submissionGit(t, f.source, "for-each-ref", "--format=%(refname) %(objectname)", submissionHeads)
	future = time.Now().Add(time.Minute)
	err = f.publish(t, ctx, "replacement-finalizer", 2, future, future)
	if scenario == "same tree at different commit" {
		if err == nil || !strings.Contains(err.Error(), "already points to a different commit") {
			t.Fatalf("expected retry to refuse changed ref, got %v", err)
		}
		f.assertNoReceipt(t)
		if got := submissionGit(t, f.source, gitRevParseCommand, f.ref); got != f.intent.ReviewedCommit {
			t.Fatalf("retry overwrote moved ref: %s", got)
		}
		return
	}

	if scenario == "revised plan" {
		if !errors.Is(err, store.ErrConflict) {
			t.Fatalf("expected stale revision to be rejected on retry, got %v", err)
		}
		f.assertNoReceipt(t)
		if got := submissionGit(t, f.source, "for-each-ref", "--format=%(refname) %(objectname)", submissionHeads); got != refs {
			t.Fatalf("stale retry changed local refs: %s", got)
		}
		return
	}

	requireWorkflowSuccess(t, err)
	a := agentAttempt{agentRun: &agentRun{Engine: f.engine}}
	complete, err := a.completedFinalization(ctx, f.source, f.key, f.intent)
	requireWorkflowSuccess(t, err)
	if !complete {
		t.Fatal("retry could not reconcile the exact durable receipt")
	}
	receipt, err := f.engine.Store.Get(ctx, "finalizations", f.key)
	requireWorkflowSuccess(t, err)
	receipts, err := f.engine.Store.List(ctx, "finalizations")
	requireWorkflowSuccess(t, err)
	if got := submissionGit(t, f.source, "for-each-ref", "--format=%(refname) %(objectname)", submissionHeads); got != refs {
		t.Fatalf("retry changed local refs: %s", got)
	}
	if len(receipts) != 1 || receipt.Version != 1 || submissionGit(t, f.intent.Worktree, gitRevParseCommand, "HEAD") != f.intent.ReviewedCommit {
		t.Fatal("retry duplicated receipt or changed the reviewed worktree")
	}
}

func TestLocalFinalizationRefusesExpiredWorkerAtPublication(t *testing.T) {
	for _, expired := range []string{"lease", "deadline"} {
		t.Run(expired, func(t *testing.T) {
			f := newFinalizationInterruption(t)
			now := time.Now()
			expires, deadline := now.Add(time.Minute), now.Add(time.Minute)
			if expired == "lease" {
				expires = now.Add(-time.Second)
			} else {
				deadline = now.Add(-time.Second)
			}
			if err := f.publish(t, t.Context(), "expired-finalizer", 1, expires, deadline); !errors.Is(err, store.ErrConflict) {
				t.Fatalf("expired %s reached publication: %v", expired, err)
			}
			f.assertNoReceipt(t)
			if _, err := submissionGitRun(t.Context(), f.source, "show-ref", "--verify", "--quiet", f.ref); err == nil {
				t.Fatal("expired worker published a delivery ref")
			}
		})
	}
}
