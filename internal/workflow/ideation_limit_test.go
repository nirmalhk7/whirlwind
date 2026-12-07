package workflow

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

func TestScheduledIdeationResumesBelowDraftLimitAndFillsOnlyFreeSlots(t *testing.T) {
	f := prepareNoveltyTest(t, nil)
	ctx := t.Context()
	seedDraftIdeas(t, f.engine.Store, f.project.ID, 12)
	when := time.Date(2026, 12, 6, 16, 0, 0, 0, time.UTC)
	schedule := IdeationSchedule{Cron: "CRON_TZ=UTC */5 * * * *"}
	before, err := f.engine.Store.List(ctx, "inbox")
	requireWorkflowSuccess(t, err)

	f.engine.runIdeationSchedule(ctx, schedule, when)
	if f.fixture.generations != 0 {
		t.Fatalf("scheduled Ideation started at 12 drafts: %d calls", f.fixture.generations)
	}
	notices, err := f.engine.Store.List(ctx, "inbox")
	requireWorkflowSuccess(t, err)
	if !reflect.DeepEqual(before, notices) {
		t.Fatalf("full backlog posted an Inbox notice: %v", notices)
	}

	record, err := f.engine.Store.Get(ctx, "ideas", f.project.ID+"-draft-0")
	requireWorkflowSuccess(t, err)
	archived, err := store.Decode[model.Idea](record)
	requireWorkflowSuccess(t, err)
	archived.ArchivedAt = when.Format(time.RFC3339)
	requireWorkflowSuccess(t, f.engine.Store.Put(ctx, "ideas", record.ID, archived, record.Version))

	f.engine.runIdeationSchedule(ctx, schedule, when)
	ideas, err := f.engine.Store.List(ctx, "ideas")
	requireWorkflowSuccess(t, err)
	if f.fixture.generations != 1 || len(ideas) != 13 {
		t.Fatalf("scheduled run should add one draft to the 12 saved ideas, including the archived one: calls=%d saved=%d", f.fixture.generations, len(ideas))
	}
	notices, err = f.engine.Store.List(ctx, "inbox")
	requireWorkflowSuccess(t, err)
	if len(notices) != len(before)+1 {
		t.Fatalf("expected only the new draft notice, got %v", notices)
	}
	for _, row := range notices {
		notice, err := store.Decode[model.Notification](row)
		requireWorkflowSuccess(t, err)
		if notice.Kind == "ideas_ready" && strings.Contains(notice.Message, "draft limit") {
			return
		}
	}
	t.Fatal("partial batch did not explain the draft limit")
}

func TestManualIdeationLimitOnlyCountsDraftsForItsProject(t *testing.T) {
	f := prepareNoveltyTest(t, nil)
	ctx := t.Context()
	other := model.Project{ID: "other-project", Name: "Other", Path: t.TempDir()}
	requireWorkflowSuccess(t, f.engine.Store.Put(ctx, "projects", other.ID, other, 0))
	seedDraftIdeas(t, f.engine.Store, other.ID, 12)
	requireWorkflowSuccess(t, f.engine.Ideate(ctx, f.project, "2026-12-06"))
	seedDraftIdeas(t, f.engine.Store, f.project.ID, 9)
	if err := f.engine.Ideate(ctx, f.project, "2026-12-06"); !errors.Is(err, store.ErrIdeationDraftLimit) || f.fixture.generations != 1 {
		t.Fatalf("manual Ideation should stop above 12 local drafts: calls=%d err=%v", f.fixture.generations, err)
	}
}

func seedDraftIdeas(t *testing.T, s *store.Store, project string, count int) {
	t.Helper()
	ctx := t.Context()
	run := project + "-saved-ideation"
	requireWorkflowSuccess(t, s.Put(ctx, "operations", run, model.Operation{Kind: "ideation", Subject: project, Stage: "complete"}, 0))
	for n := range count {
		id := fmt.Sprintf("%s-draft-%d", project, n)
		idea := model.Idea{
			ID: id, ProjectID: project, RunID: run, Direction: "expand",
			Title: id, What: "Existing draft " + id, Why: "Earlier issue " + id,
			Where: "catalog", HowItHelps: "Preserve previous work", DecisionStatus: "draft", NoveltyMethod: "legacy_llm",
		}
		requireWorkflowSuccess(t, s.Put(ctx, "ideas", id, idea, 0))
	}
}
