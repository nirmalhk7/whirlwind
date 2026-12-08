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
