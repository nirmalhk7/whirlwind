package workflow

import (
	"testing"
	"time"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

func TestCronQueuesEachEligibleProjectOnceAndIgnoresManualRequests(t *testing.T) {
	fixture := prepareNoveltyTest(t, nil)
	e := fixture.engine
	setOnboardingProjectStatus(t, e, fixture.project, "approved")
	for _, trigger := range []string{"project_registration", "manual"} {
		queuedOnboardingIdeation(t, e, fixture.project, trigger, map[string]any{"trigger": trigger})
	}
	gitless := fixture.project
	gitless.ID, gitless.Path = "gitless", t.TempDir()
	requireWorkflowSuccess(t, e.Store.Put(t.Context(), "projects", gitless.ID, gitless, 0))
	schedule := DefaultSettings().Ideation
	if schedule.Cron != "*/10 * * * *" {
		t.Fatalf("default cron = %q", schedule.Cron)
	}
	now := time.Date(2026, 12, 8, 2, 10, 0, 0, time.UTC)
	for _, offset := range []time.Duration{0, time.Second} {
		requireWorkflowSuccess(t, e.enqueueScheduledIdeation(t.Context(), schedule, now.Add(offset)))
	}
	e.dispatchQueuedIdeation(t.Context())
	e.background.Wait()
	operations, err := e.Store.List(t.Context(), "operations")
	requireWorkflowSuccess(t, err)
	var count int
	for _, row := range operations {
		op, err := store.Decode[model.Operation](row)
		requireWorkflowSuccess(t, err)
		if isScheduledIdeation(op) {
			count++
			if op.Subject != fixture.project.ID || op.Stage != "complete" {
				t.Fatalf("unexpected scheduled operation: %+v", op)
			}
		} else if op.Kind == "ideation" && op.Stage != "queued" {
			t.Fatalf("manual or registration operation ran: %+v", op)
		}
	}
	if count != 1 || fixture.fixture.generations != 1 {
		t.Fatalf("scheduled operations=%d, generations=%d", count, fixture.fixture.generations)
	}
}

func TestCronSkipsFullProjectUntilDraftSpaceOpens(t *testing.T) {
	f := prepareNoveltyTest(t, nil)
	e, ctx := f.engine, t.Context()
	setOnboardingProjectStatus(t, e, f.project, "approved")
	seedDraftIdeas(t, e.Store, f.project.ID, 12)
	schedule := IdeationSchedule{Cron: "CRON_TZ=UTC */10 * * * *"}
	now := time.Date(2026, 12, 8, 2, 10, 0, 0, time.UTC)
	for _, offset := range []time.Duration{0, 10 * time.Minute} {
		requireWorkflowSuccess(t, e.enqueueScheduledIdeation(ctx, schedule, now.Add(offset)))
	}
	queued, err := e.Store.QueuedIdeationOperations(ctx)
	requireWorkflowSuccess(t, err)
	if len(queued) != 0 {
		t.Errorf("full project queued %d ideation runs", len(queued))
	}
	e.dispatchQueuedIdeation(ctx)
	e.background.Wait()
	if f.fixture.generations != 0 {
		t.Fatalf("full project generated ideas: %d calls", f.fixture.generations)
	}

	draft, err := e.Store.Get(ctx, "ideas", f.project.ID+"-draft-0")
	requireWorkflowSuccess(t, err)
	idea, err := store.Decode[model.Idea](draft)
	requireWorkflowSuccess(t, err)
	idea.ArchivedAt = now.Format(time.RFC3339)
	requireWorkflowSuccess(t, e.Store.Put(ctx, "ideas", draft.ID, idea, draft.Version))

	requireWorkflowSuccess(t, e.enqueueScheduledIdeation(ctx, schedule, now.Add(20*time.Minute)))
	e.dispatchQueuedIdeation(ctx)
	e.background.Wait()
	ops, err := e.Store.List(ctx, "operations")
	requireWorkflowSuccess(t, err)
	for _, row := range ops {
		op, err := store.Decode[model.Operation](row)
		requireWorkflowSuccess(t, err)
		if isScheduledIdeation(op) && (op.StartedAt != "2026-12-08T02:30:00Z" || op.Stage == "queued") {
			t.Errorf("unexpected scheduled run after archiving a draft: %+v", op)
		}
	}
	if f.fixture.generations != 1 {
		t.Fatalf("expected one generation after archiving a draft, got %d", f.fixture.generations)
	}
}

func TestDailyRetiresQueuedIdeationForProjectAtDraftLimit(t *testing.T) {
	f := prepareNoveltyTest(t, nil)
	e, ctx := f.engine, t.Context()
	setOnboardingProjectStatus(t, e, f.project, "approved")
	seedDraftIdeas(t, e.Store, f.project.ID, 12)
	queuedOnboardingIdeation(t, e, f.project, "old-cron", map[string]any{
		"trigger": scheduledIdeationTrigger, "eligible_at": "2099-01-01T00:00:00Z",
	})

	e.Daily(ctx)
	e.background.Wait()
	op, _ := inspectOnboardingIdeation(t, e, "old-cron")
	if op.Stage != "interrupted" || op.FinishedAt == "" {
		t.Errorf("full project kept a waiting run: %+v", op)
	}
	queued, err := e.Store.QueuedIdeationOperations(ctx)
	requireWorkflowSuccess(t, err)
	if len(queued) != 0 || f.fixture.generations != 0 {
		t.Fatalf("full project has %d queued runs and %d generation calls", len(queued), f.fixture.generations)
	}
}
