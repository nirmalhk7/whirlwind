package workflow

import (
	"context"
	"errors"
	"testing"
	"time"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

const (
	outcomePartialRunID = "partial-run"
)

func TestParityIdeationPreservesPartialOutcome(t *testing.T) {
	f := prepareNoveltyTest(t, []string{`{"unique":true}`})
	ctx := context.Background()
	// Persist one accepted direction before interrupted generation is resumed.
	op := model.Operation{Kind: "ideation", Subject: f.project.ID, Stage: "running", Owner: f.engine.owner, Input: map[string]string{"day": "2026-11-11"}}
	requireWorkflowSuccess(t, f.engine.Store.Put(ctx, "operations", outcomePartialRunID, op, 0))
	lease, err := f.engine.Store.Claim(ctx, "generation:"+f.project.ID, f.engine.owner, time.Minute)
	requireWorkflowSuccess(t, err)
	ctx = store.WithLeaseFence(ctx, "generation:"+f.project.ID, lease)
	id, _, err := f.engine.Store.ReserveIdeaCandidate(ctx, outcomePartialRunID, "expand")
	requireWorkflowSuccess(t, err)
	idea := model.Idea{Title: "Invoice export", ID: id, ProjectID: f.project.ID, RunID: outcomePartialRunID, Direction: "expand", What: "Export invoices", Why: "Keep accounting accurate", Where: "billing", HowItHelps: "Review totals", DecisionStatus: "draft", NoveltyMethod: "legacy_llm"}
	candidate := model.Direction{
		ID: id, ProjectID: f.project.ID, Category: "expand", Title: idea.Title,
		IdeaFields: &model.IdeaDraft{What: idea.What, Why: idea.Why, Where: idea.Where, HowItHelps: idea.HowItHelps},
		Problem:    idea.Why, Description: idea.HowItHelps, Components: []string{"billing"},
	}
	idea.Components = candidate.Components
	requireWorkflowSuccess(t, f.engine.Store.RecordGeneratedIdeaCandidates(ctx, map[string]model.Direction{id: candidate}))
	requireWorkflowSuccess(t, f.engine.Store.RecordLocalIdeaSimilarity(ctx, id, 0, ""))
	requireWorkflowSuccess(t, f.engine.Store.CompleteIdeaCandidate(ctx, id, &idea, ""))
	requireWorkflowSuccess(t, f.engine.Store.Release(ctx, "generation:"+f.project.ID, f.engine.owner, lease.Fence))
	ctx = context.Background()
	// Exhaust only remaining directions, making completion deterministically partial.
	for _, direction := range []string{"optimize", "harden", "simplify"} {
		for n := 0; n < 5; n++ {
			candidate, _, err := f.engine.Store.ReserveIdeaCandidate(ctx, outcomePartialRunID, direction)
			requireWorkflowSuccess(t, err)
			requireWorkflowSuccess(t, f.engine.Store.CompleteIdeaCandidate(ctx, candidate, nil, "similar candidate"))
		}
	}
	failure := f.engine.Ideate(WithOperation(ctx, outcomePartialRunID), f.project, "2026-11-11")
	if !errors.Is(failure, errIncompleteIdeation) {
		t.Fatalf("resumed ideation outcome: %v", failure)
	}
	requireWorkflowSuccess(t, f.engine.finishIdeationOperation(ctx, outcomePartialRunID, failure))
	saved, err := f.engine.Store.Get(ctx, "operations", outcomePartialRunID)
	requireWorkflowSuccess(t, err)
	result, _ := store.Decode[model.Operation](saved)
	if result.Stage != "partial" || result.FailureKind != model.IdeationNoQualifyingDirection {
		t.Fatalf("accepted direction lost in aggregate outcome: %+v", result)
	}
	var count int
	if err := f.engine.Store.DB.QueryRow("SELECT count(*) FROM ideation_directions WHERE run_id='partial-run' AND status='error' AND error_reason<>''").Scan(&count); err != nil || count != 3 {
		t.Fatalf("failed directions lack durable reasons: %d %v", count, err)
	}
}

func TestParityExhaustedDirectionDoesNotConsumeOtherDirectionAllowances(t *testing.T) {
	e, _, _ := testEngine(t)
	ctx := context.Background()
	if err := e.Store.Put(ctx, "operations", "run", model.Operation{Kind: "ideation", Subject: "p", Stage: "running"}, 0); err != nil {
		t.Fatal(err)
	}
	for n := 0; n < 5; n++ {
		id, _, err := e.Store.ReserveIdeaCandidate(ctx, "run", "expand")
		if err != nil {
			t.Fatal(err)
		}
		if err := e.Store.CompleteIdeaCandidate(ctx, id, nil, "similar"); err != nil {
			t.Fatal(err)
		}
	}
	ids, err := e.reserveDirectionCandidates(ctx, "run", nil)
	if err != nil || len(ids) != 3 || ids["expand"] != "" {
		t.Fatalf("one exhausted direction blocked independent candidates: %+v %v", ids, err)
	}
	var count int
	if err := e.Store.DB.QueryRow("SELECT candidate_count FROM ideation_directions WHERE run_id='run' AND direction='expand'").Scan(&count); err != nil || count != 5 {
		t.Fatalf("exhausted direction got extra allowance: %d %v", count, err)
	}
}

func TestParityIdeationIgnoresModelCandidatesWithoutRemainingAllowance(t *testing.T) {
	f := prepareNoveltyTest(t, []string{`{"unique":true}`})
	ctx := context.Background()
	if err := f.engine.Store.Put(ctx, "operations", "run", model.Operation{Kind: "ideation", Subject: f.project.ID, Stage: "running"}, 0); err != nil {
		t.Fatal(err)
	}
	for n := 0; n < 5; n++ {
		id, _, err := f.engine.Store.ReserveIdeaCandidate(ctx, "run", "expand")
		if err != nil {
			t.Fatal(err)
		}
		if err := f.engine.Store.CompleteIdeaCandidate(ctx, id, nil, "similar"); err != nil {
			t.Fatal(err)
		}
	}
	err := f.engine.Ideate(WithOperation(ctx, "run"), f.project, "2026-11-11")
	if err == nil {
		t.Fatal("model bypassed exhausted direction allowance")
	}
	ideas, err := f.engine.Store.List(ctx, "ideas")
	if err != nil || len(ideas) != 3 {
		t.Fatalf("remaining independent directions lost: %d %v", len(ideas), err)
	}
	for _, record := range ideas {
		idea, err := store.Decode[model.Idea](record)
		if err != nil || idea.Direction == "expand" {
			t.Fatalf("unbudgeted model candidate persisted: %+v %v", idea, err)
		}
	}
}

func TestIdeationFinalizerCompletesWhenNoIdeaQualifies(t *testing.T) {
	e, _, _ := testEngine(t)
	ctx := t.Context()
	op := model.Operation{Kind: "ideation", Stage: "running", Owner: e.owner}
	requireWorkflowSuccess(t, e.Store.Put(ctx, "operations", "run", op, 0))
	requireWorkflowSuccess(t, e.finishIdeationOperation(ctx, "run", errIncompleteIdeation))
	record, err := e.Store.Get(ctx, "operations", "run")
	requireWorkflowSuccess(t, err)
	saved, err := store.Decode[model.Operation](record)
	requireWorkflowSuccess(t, err)
	if saved.Stage != "complete" || saved.FailureKind != model.IdeationNoQualifyingDirection || saved.FinishedAt == "" {
		t.Fatalf("empty ideation should finish with a typed outcome: %+v", saved)
	}
}

func TestEmptyIdeationStopsGeneration(t *testing.T) {
	for _, n := range []int{0, 1} {
		f := prepareNoveltyTest(t, nil)
		f.fixture.batch = nil
		if n > 0 {
			f.fixture.batches = [][]model.Direction{ideaBatch(t)[:n]}
		}
		ctx := t.Context()
		err := f.engine.Ideate(ctx, f.project, "2026-12-15")
		want := "completed"
		if n == 1 {
			want = "partial"
		}
		if f.fixture.generations != n+1 || (n == 0 && err != nil) || (n == 1 && !errors.Is(err, errIncompleteIdeation)) {
			t.Fatalf("saved %d: calls=%d err=%v", n, f.fixture.generations, err)
		}
		_, err = f.engine.Store.Get(ctx, "discovery_scans", f.project.ID)
		requireWorkflowSuccess(t, err)
		var status, reason string
		var ideas, unfinished, failed int
		requireWorkflowSuccess(t, f.engine.Store.DB.QueryRow(`SELECT status,error_reason,(SELECT count(*) FROM ideas WHERE run_id=r.run_id),
 (SELECT count(*) FROM idea_candidates WHERE run_id=r.run_id AND status IN ('generating','generated')),
 (SELECT count(*) FROM ideation_directions WHERE run_id=r.run_id AND status='error') FROM ideation_runs r WHERE project_id=?`, f.project.ID).Scan(&status, &reason, &ideas, &unfinished, &failed))
		if status != want || ideas != n || unfinished != 0 || n == 0 && (reason != "" || failed != 0) {
			t.Fatalf("status=%s reason=%q ideas=%d open=%d errors=%d", status, reason, ideas, unfinished, failed)
		}
	}
}

func TestBaseraEmptyHistory(t *testing.T) {
	f := prepareNoveltyTest(t, nil)
	f.fixture.batch = nil
	ctx := WithOperation(t.Context(), historyFixtureRunID)
	e := f.engine
	requireWorkflowSuccess(t, e.Store.Put(ctx, "operations", historyFixtureRunID, model.Operation{Kind: "ideation", Subject: f.project.ID, Stage: "running", Owner: e.owner}, 0))
	requireWorkflowSuccess(t, e.pinIdeationRunIdentity(ctx, f.project))
	prompt, previous, snapshot, _, err := e.prepareDiscovery(ctx, f.project)
	requireWorkflowSuccess(t, err)
	snapshot.HistoryContextBytes, snapshot.PlanContextBytes = 2434, 2
	_, err = e.generateDirections(ctx, f.project, prompt, previous, snapshot)
	if err != nil || f.fixture.generations != 1 {
		t.Errorf("calls=%d err=%v", f.fixture.generations, err)
	}
	var count int
	requireWorkflowSuccess(t, e.Store.DB.QueryRow("SELECT count(*) FROM idea_candidates WHERE status='generating'").Scan(&count))
	if count != 0 {
		t.Errorf("left %d generating candidates", count)
	}
}

func TestMalformedIdeationRetriesBeforeEmpty(t *testing.T) {
	f := prepareNoveltyTest(t, nil)
	f.fixture.responses = []string{"null", "[] trailing", "[", `[{"direction":"unknown"}]`, " [ ] "}
	requireWorkflowSuccess(t, f.engine.Ideate(t.Context(), f.project, "2026-12-15"))
	if f.fixture.generations != 5 {
		t.Fatalf("calls=%d", f.fixture.generations)
	}
}

func TestIdeationRestartChecksRemainingBeforeReservation(t *testing.T) {
	f := prepareNoveltyTest(t, nil)
	e := f.engine
	ctx := WithOperation(t.Context(), historyFixtureRunID)
	requireWorkflowSuccess(t, e.Store.Put(ctx, "operations", historyFixtureRunID, model.Operation{Kind: "ideation", Subject: f.project.ID, Stage: "running", Owner: e.owner}, 0))
	_, err := e.Store.InitializeIdeationHistoryBudget(ctx, historyFixtureRunID, f.project.ID, 12000)
	requireWorkflowSuccess(t, err)
	_, err = e.Store.ConsumeIdeationHistory(ctx, historyFixtureRunID, f.project.ID, 9744)
	requireWorkflowSuccess(t, err)
	_, err = e.generateDirections(ctx, f.project, "test", nil, discoverySnapshot{HistoryContextBytes: 2436})
	if !errors.Is(err, errIdeationHistoryBudget) {
		t.Fatal(err)
	}
	var count int
	requireWorkflowSuccess(t, e.Store.DB.QueryRow("SELECT count(*) FROM idea_candidates").Scan(&count))
	if count != 0 || f.fixture.generations != 0 {
		t.Fatalf("reservations=%d generations=%d", count, f.fixture.generations)
	}
}

func TestMalformedIdeationExhaustsGenerationBudget(t *testing.T) {
	f := prepareNoveltyTest(t, nil)
	f.fixture.responses = []string{"[", "[", "[", "[", "["}
	err := f.engine.Ideate(t.Context(), f.project, "2026-12-15")
	if !errors.Is(err, ErrMalformedRoleOutput) || f.fixture.generations != 5 {
		t.Fatalf("calls=%d err=%v", f.fixture.generations, err)
	}
}

func TestFailedIdeationClosesReservations(t *testing.T) {
	e, _, _ := testEngine(t)
	ctx := t.Context()
	op := model.Operation{Kind: "ideation", Subject: "p", Stage: "running", Owner: e.owner}
	requireWorkflowSuccess(t, e.Store.Put(ctx, "operations", historyFixtureRunID, op, 0))
	_, err := e.reserveDirectionCandidates(ctx, historyFixtureRunID, nil)
	requireWorkflowSuccess(t, err)
	requireWorkflowSuccess(t, e.finishQueuedIdeation(ctx, historyFixtureRunID, errors.New("provider offline")))
	var count int
	requireWorkflowSuccess(t, e.Store.DB.QueryRow("SELECT count(*) FROM idea_candidates c JOIN ideation_runs r ON r.run_id=c.run_id WHERE r.status='error' AND c.status='rejected' AND c.reason='provider offline'").Scan(&count))
	if count != 4 {
		t.Fatalf("closed %d reservations on failure", count)
	}
}

func TestFiveGenerationAttemptsFitRunBudget(t *testing.T) {
	f := prepareNoveltyTest(t, nil)
	f.fixture.responses = []string{"[", "[", "[", "[", "[]"}
	e := f.engine
	ctx := WithOperation(t.Context(), historyFixtureRunID)
	requireWorkflowSuccess(t, e.Store.Put(ctx, "operations", historyFixtureRunID, model.Operation{Kind: "ideation", Subject: f.project.ID, Stage: "running", Owner: e.owner}, 0))
	requireWorkflowSuccess(t, e.pinIdeationRunIdentity(ctx, f.project))
	prompt, previous, snapshot, _, err := e.prepareDiscovery(ctx, f.project)
	requireWorkflowSuccess(t, err)
	snapshot.HistoryContextBytes, snapshot.PlanContextBytes = discoveryHistoryBudgets(e.settings(ctx).Ideation)
	_, err = e.generateDirections(ctx, f.project, prompt, previous, snapshot)
	requireWorkflowSuccess(t, err)
	var used int
	requireWorkflowSuccess(t, e.Store.DB.QueryRow("SELECT history_tokens_used FROM ideation_runs WHERE run_id=?", historyFixtureRunID).Scan(&used))
	if used != 12000 || f.fixture.generations != 5 {
		t.Fatalf("used %d units for %d calls", used, f.fixture.generations)
	}
}

func TestGeneratedBatchResumesWithoutHistoryDebit(t *testing.T) {
	f := prepareNoveltyTest(t, nil)
	e := f.engine
	ctx := WithOperation(t.Context(), historyFixtureRunID)
	requireWorkflowSuccess(t, e.Store.Put(ctx, "operations", historyFixtureRunID, model.Operation{Kind: "ideation", Subject: f.project.ID, Stage: "running", Owner: e.owner}, 0))
	_, err := e.Store.InitializeIdeationHistoryBudget(ctx, historyFixtureRunID, f.project.ID, 12000)
	requireWorkflowSuccess(t, err)
	_, err = e.Store.ConsumeIdeationHistory(ctx, historyFixtureRunID, f.project.ID, 12000)
	requireWorkflowSuccess(t, err)
	ids, err := e.reserveDirectionCandidates(ctx, historyFixtureRunID, nil)
	requireWorkflowSuccess(t, err)
	batch := ideaBatch(t)
	for i := range batch {
		setFixtureImplementationAssessment(t, f.project.Path, &batch[i])
	}
	batch, err = decodeGeneratedIdeas(string(fixtureGeneratedIdeasJSON(t, batch)))
	requireWorkflowSuccess(t, err)
	generated := map[string]model.Direction{}
	for i := range batch {
		d := &batch[i]
		d.ID, d.ProjectID = ids[d.Category], f.project.ID
		generated[d.ID] = *d
	}
	requireWorkflowSuccess(t, e.Store.RecordGeneratedIdeaCandidates(ctx, generated))
	requireWorkflowSuccess(t, e.Ideate(ctx, f.project, "2026-12-15"))
	ideas, err := e.acceptedRunDirections(ctx, historyFixtureRunID)
	requireWorkflowSuccess(t, err)
	if f.fixture.generations != 0 || len(ideas) != 4 {
		t.Fatalf("calls=%d ideas=%d", f.fixture.generations, len(ideas))
	}
}
