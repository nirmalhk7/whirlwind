package workflow

import (
	"testing"
	"time"

	"whirlwind/internal/model"
)

func TestScheduledIdeationSurvivesCompetingGenerationLease(t *testing.T) {
	f := prepareNoveltyTest(t, nil)
	ctx, engine := t.Context(), f.engine
	setOnboardingProjectStatus(t, engine, f.project, "approved")
	const id = "scheduled-retry"
	queuedOnboardingIdeation(t, engine, f.project, id, map[string]any{"day": onboardingFixtureDay, "trigger": scheduledIdeationTrigger})
	key, owner := "generation:"+f.project.ID, "competing-generation"
	lease, err := engine.Store.Claim(ctx, key, owner, time.Minute)
	requireWorkflowSuccess(t, err)
	engine.dispatchQueuedIdeation(ctx)
	engine.background.Wait()
	retry, _ := inspectOnboardingIdeation(t, engine, id)
	if retry.Stage != "queued" || !isScheduledIdeation(retry) || f.fixture.generations != 0 {
		t.Fatalf("lease-blocked retry changed the scheduled run: %+v", retry)
	}
	requireWorkflowSuccess(t, engine.Store.Release(ctx, key, owner, lease.Fence))
	engine.dispatchQueuedIdeation(ctx)
	engine.background.Wait()
	saved, _ := inspectOnboardingIdeation(t, engine, id)
	if saved.Stage != "complete" || !isScheduledIdeation(saved) || f.fixture.generations != 1 {
		t.Fatalf("scheduled run did not recover its identity: %+v", saved)
	}
}

func TestLegacyIdeationRowsPreserveHistoryWithoutDispatch(t *testing.T) {
	f := prepareNoveltyTest(t, nil)
	ctx, engine := t.Context(), f.engine
	setOnboardingProjectStatus(t, engine, f.project, "approved")
	for _, owner := range []string{"registration", "operator"} {
		op := model.Operation{Kind: "ideation", Subject: f.project.ID, Owner: owner, Stage: "queued", Input: map[string]string{"day": onboardingFixtureDay}}
		requireWorkflowSuccess(t, engine.Store.Put(ctx, "operations", owner, op, 0))
		engine.dispatchQueuedIdeation(ctx)
		engine.background.Wait()
		saved, version := inspectOnboardingIdeation(t, engine, owner)
		if version != 1 || saved.Stage != "queued" || saved.Owner != owner || f.fixture.generations != 0 {
			t.Fatalf("legacy operation was modified or ran as a new request: %+v", saved)
		}
	}
}
