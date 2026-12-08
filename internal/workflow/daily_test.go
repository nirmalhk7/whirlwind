package workflow

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"whirlwind/internal/store"
)

const (
	dailyFixtureFirstLocalSlot  = "2026-11-23T16:00:00Z"
	dailyFixtureSecondLocalSlot = "2026-11-23T17:00:00Z"
)

func TestDisabledIdeationDoesNotCollectSources(t *testing.T) {
	e, _, _ := testEngine(t)
	ctx := context.Background()
	record, err := e.Store.Get(ctx, "settings", "global")
	if err != nil {
		t.Fatal(err)
	}
	settings := e.settings(ctx)
	settings.Ideation.Cron = ""
	if err := e.Store.Put(ctx, "settings", "global", settings, record.Version); err != nil {
		t.Fatal(err)
	}
	e.Daily(ctx)
	sources, _ := e.Store.List(ctx, "source_cache")
	if len(sources) != 0 {
		t.Fatal("automatic ideation ran while disabled")
	}
}

func TestScheduledIdeationRunsAlongsideSelectedWork(t *testing.T) {
	f := prepareNoveltyTest(t, nil)
	f.engine.running["selected-plan"] = func() {}
	when := time.Date(2026, 11, 23, 16, 0, 0, 0, time.UTC)
	f.engine.runIdeationSchedule(t.Context(), IdeationSchedule{Cron: "CRON_TZ=UTC */5 * * * *"}, when)
	ideas, err := f.engine.Store.List(t.Context(), "ideas")
	requireWorkflowSuccess(t, err)
	if f.fixture.generations == 0 || len(ideas) != 4 {
		t.Fatalf("selected work blocked scheduled Ideation: provider calls=%d, saved ideas=%d", f.fixture.generations, len(ideas))
	}
}

func TestScheduledIdeationWaitsForSetupWithoutConsumingOccurrence(t *testing.T) {
	f := prepareNoveltyTest(t, nil)
	e, ctx := f.engine, t.Context()
	when := time.Date(2026, 11, 23, 16, 0, 0, 0, time.UTC)
	schedule := IdeationSchedule{Cron: "CRON_TZ=UTC */5 * * * *"}
	key := f.project.ID + ":" + dailyFixtureFirstLocalSlot
	for _, status := range []string{"draft", "error"} {
		setOnboardingProjectStatus(t, e, f.project, status)
		e.runIdeationSchedule(ctx, schedule, when)
		if f.fixture.generations != 0 {
			t.Fatalf("project in %s reached the provider %d times", status, f.fixture.generations)
		}
		if _, err := e.Store.Get(ctx, "schedules", key); err != store.ErrNotFound {
			t.Fatalf("blocked setup consumed the occurrence: %v", err)
		}
	}
	setOnboardingProjectStatus(t, e, f.project, "approved")
	for range 2 {
		e.runIdeationSchedule(ctx, schedule, when)
	}
	if f.fixture.generations != 1 {
		t.Fatalf("approved project generated %d times, want exactly one", f.fixture.generations)
	}
}

func TestScheduledIdeationRejectsStaleReadyProject(t *testing.T) {
	f := prepareNoveltyTest(t, nil)
	stale := f.project
	stale.Status = "approved"
	setOnboardingProjectStatus(t, f.engine, f.project, "error")
	requireWorkflowSuccess(t, f.engine.runScheduledIdeation(t.Context(), stale, "2026-11-24", stale.ID+":"+"2026-11-24"))
	if f.fixture.generations != 0 {
		t.Fatal("scheduled ideation launched using a project snapshot that predated setup failure")
	}
}

func TestConfiguredIdeationDueDateAcrossTimezoneAndDST(t *testing.T) {
	schedule := IdeationSchedule{Cron: "CRON_TZ=America/Denver 30 9 * * *"}
	for _, tc := range []struct{ now, day string }{
		{"2026-10-14T15:29:00Z", "2026-10-13"},
		{"2026-10-14T15:30:00Z", "2026-10-14"},
		{"2026-11-01T16:29:00Z", "2026-10-31"},
		{"2026-11-01T16:30:00Z", "2026-11-01"},
	} {
		now, _ := time.Parse(time.RFC3339, tc.now)
		got, err := schedule.DueDay(now)
		if err != nil || got != tc.day {
			t.Fatalf("%s: day=%s error=%v", tc.now, got, err)
		}
	}
	// The nonexistent local minute does not match the crontab expression.
	schedule.Cron = "CRON_TZ=America/Denver 30 2 * * *"
	now, _ := time.Parse(time.RFC3339, "2026-03-08T09:00:00Z")
	if got, err := schedule.DueDay(now); err != nil || got != "2026-03-07" {
		t.Fatalf("DST gap: %s %v", got, err)
	}
}

func TestCrontabIdeationSelectsLatestMatchingMinute(t *testing.T) {
	var schedule IdeationSchedule
	if err := json.Unmarshal([]byte(`{"cron":"CRON_TZ=America/Denver 0 9,10 * * MON-FRI"}`), &schedule); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct{ now, want string }{
		{"2026-11-23T15:59:59Z", "2026-11-20T17:00:00Z"},
		{dailyFixtureFirstLocalSlot, dailyFixtureFirstLocalSlot},
		{"2026-11-23T16:59:59Z", dailyFixtureFirstLocalSlot},
		{dailyFixtureSecondLocalSlot, dailyFixtureSecondLocalSlot},
		{"2026-11-28T18:00:00Z", "2026-11-27T17:00:00Z"},
	} {
		now, err := time.Parse(time.RFC3339, test.now)
		if err != nil {
			t.Fatal(err)
		}
		start, err := schedule.latestOccurrence(now)
		if err != nil || start.UTC().Format(time.RFC3339) != test.want {
			t.Fatalf("at %s got %s, %v; want %s", test.now, start, err, test.want)
		}
	}
}

func TestCrontabRepeatedDSTMinuteKeepsDistinctOccurrences(t *testing.T) {
	schedule := IdeationSchedule{Cron: "CRON_TZ=America/Denver 30 1 * * *"}
	for _, value := range []string{"2026-11-01T07:30:00Z", "2026-11-01T08:30:00Z"} {
		now, err := time.Parse(time.RFC3339, value)
		if err != nil {
			t.Fatal(err)
		}
		got, err := schedule.latestOccurrence(now)
		if err != nil || !got.Equal(now) {
			t.Fatalf("at %s got %s (%v)", now, got, err)
		}
	}
}

func TestCrontabDispatchDeduplicatesByOccurrence(t *testing.T) {
	e, task, _ := testEngine(t)
	e.GitHub = disconnectedGitHub{}
	ctx := context.Background()
	schedule := IdeationSchedule{Cron: "CRON_TZ=America/Denver 0 9,10 * * MON-FRI"}
	for _, when := range []string{dailyFixtureFirstLocalSlot, "2026-11-23T16:00:02Z", dailyFixtureSecondLocalSlot} {
		now, err := time.Parse(time.RFC3339, when)
		if err != nil {
			t.Fatal(err)
		}
		e.runIdeationSchedule(ctx, schedule, now)
	}
	for _, when := range []string{dailyFixtureFirstLocalSlot, dailyFixtureSecondLocalSlot} {
		record, err := e.Store.Get(ctx, "schedules", task.ProjectID+":"+when)
		if err != nil || record.Version != 1 {
			t.Fatalf("%s: expected a single recorded outcome, got version %d (%v)", when, record.Version, err)
		}
		if !strings.Contains(string(record.Data), `"day":"2026-11-23"`) {
			t.Fatalf("display date lost: %s", record.Data)
		}
	}
}

func TestScheduledIdeationAdmissionRejectsProjectChangedBeforeRunWrite(t *testing.T) {
	f := prepareNoveltyTest(t, nil)
	e := f.engine
	ctx := context.WithValue(t.Context(), ideationScheduleSlotKey{}, time.Date(2026, 11, 23, 16, 0, 0, 0, time.UTC))
	setOnboardingProjectStatus(t, e, f.project, "approved")
	project, version, err := e.ideationProject(ctx, f.project.ID)
	requireWorkflowSuccess(t, err)
	setOnboardingProjectStatus(t, e, f.project, "error")
	if _, _, err := e.ensureIdeationOperation(ctx, project, "2026-11-23", version); err != errIdeationSetupPending {
		t.Fatalf("run admitted using stale project version: %v", err)
	}
	records, err := e.Store.List(ctx, "operations")
	requireWorkflowSuccess(t, err)
	if len(records) != 0 {
		t.Fatal("rejected admission wrote an ideation operation")
	}
}

func TestEveryMinuteCronSelectsCurrentMinute(t *testing.T) {
	now := time.Date(2026, 12, 7, 8, 46, 46, 0, time.UTC)
	slot, err := (IdeationSchedule{Cron: "CRON_TZ=UTC * * * * *"}).latestOccurrence(now)
	if err != nil || !slot.Equal(now.Truncate(time.Minute)) {
		t.Fatalf("latest occurrence: %v, %v", slot, err)
	}
}
