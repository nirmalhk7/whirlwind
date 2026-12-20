package workflow

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"whirlwind/internal/model"
	"whirlwind/internal/provider"
	"whirlwind/internal/store"
)

func TestSameProjectCronRunsOverlapWithoutPublishingDuplicates(t *testing.T) {
	f := prepareNoveltyTest(t, nil)
	e := f.engine
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	setOnboardingProjectStatus(t, e, f.project, "approved")

	settings := e.settings(ctx)
	settings.Admission.Pools = nil
	current, err := e.Store.Get(ctx, "settings", "global")
	requireWorkflowSuccess(t, err)
	requireWorkflowSuccess(t, e.Store.Put(ctx, "settings", "global", settings, current.Version))

	started := make(chan provider.Input, 2)
	release := make(chan struct{})
	var runs sync.Map
	e.Adapter = func(model.Provider) provider.Adapter {
		return connectionAdapterFunc(func(ctx context.Context, in provider.Input, _ provider.Hooks) (provider.Output, error) {
			reply := provider.Output{Text: "[]", SessionID: "fixture:" + in.OperationID}
			if _, seen := runs.LoadOrStore(in.OperationID, true); seen {
				return reply, nil
			}
			started <- in
			select {
			case <-ctx.Done():
				return provider.Output{}, ctx.Err()
			case <-release:
			}
			batch := slices.Clone(f.fixture.batch)
			for i := range batch {
				setFixtureImplementationAssessment(t, in.CWD, &batch[i])
			}
			reply.Text = string(fixtureGeneratedIdeasJSON(t, batch))
			return reply, nil
		})
	}

	now := time.Date(2026, 12, 8, 2, 10, 0, 0, time.UTC)
	schedule := IdeationSchedule{Cron: "CRON_TZ=UTC */10 * * * *"}
	for _, offset := range []time.Duration{0, 10 * time.Minute} {
		requireWorkflowSuccess(t, e.enqueueScheduledIdeation(ctx, schedule, now.Add(offset)))
	}
	e.dispatchQueuedIdeation(ctx)
	defer func() { cancel(); e.background.Wait() }()
	var first, second provider.Input
	for _, destination := range []*provider.Input{&first, &second} {
		select {
		case *destination = <-started:
		case <-ctx.Done():
			t.Fatal("two scheduled occurrences for one project did not reach ACP concurrently")
		}
	}
	if first.OperationID == second.OperationID || first.CWD == second.CWD ||
		first.Execution == nil || second.Execution == nil ||
		first.Execution.RuntimeDir == second.Execution.RuntimeDir ||
		first.Execution.SandboxName == second.Execution.SandboxName ||
		first.SessionID != "" || second.SessionID != "" {
		t.Fatal("concurrent ideation runs shared an operation, workspace, runtime, sandbox, or session")
	}
	close(release)
	e.background.Wait()

	for _, input := range []provider.Input{first, second} {
		record, err := e.Store.Get(ctx, "operations", input.OperationID)
		requireWorkflowSuccess(t, err)
		op, err := store.Decode[model.Operation](record)
		requireWorkflowSuccess(t, err)
		if op.Stage != "complete" {
			t.Errorf("operation %s ended as %s: %s", input.OperationID, op.Stage, op.Error)
		}
	}
	ideas, err := e.Store.List(ctx, "ideas")
	requireWorkflowSuccess(t, err)
	if len(ideas) != len(f.fixture.batch) {
		t.Fatalf("identical batches should publish once: got %d ideas, want %d", len(ideas), len(f.fixture.batch))
	}
}

func TestOlderIdeationCannotReplaceNewerDiscoverySnapshot(t *testing.T) {
	e, task, _ := testEngine(t)
	for _, run := range []struct{ id, at string }{
		{"newer", "2026-12-08T02:20:00Z"},
		{"older", "2026-12-08T02:10:00Z"},
	} {
		requireWorkflowSuccess(t, e.Store.Put(t.Context(), "operations", run.id, model.Operation{StartedAt: run.at}, 0))
		requireWorkflowSuccess(t, e.saveDiscoverySnapshot(WithOperation(t.Context(), run.id), task.ProjectID, discoverySnapshot{Fingerprint: run.id}))
	}
	record, err := e.Store.Get(t.Context(), "discovery_scans", task.ProjectID)
	requireWorkflowSuccess(t, err)
	snapshot, err := store.Decode[discoverySnapshot](record)
	requireWorkflowSuccess(t, err)
	if snapshot.Fingerprint != "newer" {
		t.Fatalf("older run replaced newer discovery: %s", snapshot.Fingerprint)
	}
}
