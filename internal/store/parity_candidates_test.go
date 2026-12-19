package store

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"whirlwind/internal/model"
)

const (
	testGenerationLeaseKey   = "generation:p"
	localSimilarityTestTitle = "Improve exports"
)

func TestParitySemanticNoveltyDecisionSurvivesRestartWithoutNewCandidateCharge(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := Open(path)
	requireCandidateTestOK(t, err)
	ctx := context.Background()
	parityIdea(t, s)
	_, err = s.DB.Exec(queuedCandidateInsertSQL)
	requireCandidateTestOK(t, err)
	id, ordinal, err := s.ReserveIdeaCandidate(ctx, "source", "expand")
	if err != nil || ordinal != 1 {
		t.Fatalf("reserve semantic candidate: %s %d %v", id, ordinal, err)
	}
	lease, err := s.Claim(ctx, testGenerationLeaseKey, "first-owner", time.Minute)
	requireCandidateTestOK(t, err)
	ctx = WithLeaseFence(ctx, testGenerationLeaseKey, lease)
	candidate := model.Direction{ID: id, ProjectID: "p", Category: "expand", Title: "Explore exports"}
	requireCandidateTestOK(t, s.RecordGeneratedIdeaCandidates(ctx, map[string]model.Direction{id: candidate}))
	type noveltyDecisions interface {
		IdeaCandidateNovelty(context.Context, string) (string, string, bool, error)
		RecordIdeaCandidateNovelty(context.Context, string, string, string) error
	}
	decisions, ok := any(s).(noveltyDecisions)
	if !ok {
		t.Fatal("candidate semantic outcome is not durably recorded")
	}
	requireCandidateTestOK(t, decisions.RecordIdeaCandidateNovelty(ctx, id, "duplicate", "prior-idea"))
	requireCandidateTestOK(t, s.Close())
	resumed, err := Open(path)
	requireCandidateTestOK(t, err)
	t.Cleanup(func() {
		if err := resumed.Close(); err != nil {
			t.Errorf("close resumed store: %v", err)
		}
	})
	requireCandidateTestOK(t, resumed.Release(context.Background(), testGenerationLeaseKey, "first-owner", lease.Fence))
	newLease, err := resumed.Claim(context.Background(), testGenerationLeaseKey, "second-owner", time.Minute)
	requireCandidateTestOK(t, err)
	decisions, ok = any(resumed).(noveltyDecisions)
	if !ok {
		t.Fatal("resumed store cannot read candidate semantic outcome")
	}
	decision, proposalID, found, err := decisions.IdeaCandidateNovelty(ctx, id)
	if err != nil || !found || decision != "duplicate" || proposalID != "prior-idea" {
		t.Fatalf("semantic outcome was not reused after restart: decision=%q proposal=%q found=%v err=%v", decision, proposalID, found, err)
	}
	if err := decisions.RecordIdeaCandidateNovelty(ctx, id, "distinct", "another-proposal"); !errors.Is(err, ErrLeased) {
		t.Fatalf("stale generation bypassed its lease fence: %v", err)
	}
	resumedCtx := WithLeaseFence(context.Background(), testGenerationLeaseKey, newLease)
	if err := decisions.RecordIdeaCandidateNovelty(resumedCtx, id, "distinct", "another-proposal"); !errors.Is(err, ErrConflict) {
		t.Fatalf("conflicting semantic result overwrote the persisted judgment: %v", err)
	}
	resumedID, resumedOrdinal, err := resumed.ReserveIdeaCandidate(resumedCtx, "source", "expand")
	if err != nil || resumedID != id || resumedOrdinal != ordinal {
		t.Fatalf("resume spent another candidate allowance: %s %d %v", resumedID, resumedOrdinal, err)
	}
}

func requireCandidateTestOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

const (
	queuedCandidateInsertSQL = "INSERT INTO ideation_directions(run_id,direction,status) VALUES('source','expand','queued')"
)

func TestParityCandidateAllowanceSurvivesInterruptedGeneration(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	parityIdea(t, s)
	if _, err := s.DB.Exec(queuedCandidateInsertSQL); err != nil {
		t.Fatal(err)
	}
	registry, ok := any(s).(interface {
		ReserveIdeaCandidate(context.Context, string, string) (string, int, error)
	})
	if !ok {
		t.Fatal("candidate allowances are not durably reserved before generation")
	}
	for ordinal := 1; ordinal <= 5; ordinal++ {
		id, actual, err := registry.ReserveIdeaCandidate(ctx, "source", "expand")
		if err != nil || actual != ordinal {
			t.Fatalf("reservation %d: %s %d %v", ordinal, id, actual, err)
		}
		resumed, resumedOrdinal, err := registry.ReserveIdeaCandidate(ctx, "source", "expand")
		if err != nil || resumed != id || resumedOrdinal != ordinal {
			t.Fatalf("restart manufactured new allowance: %s %d %v", resumed, resumedOrdinal, err)
		}
		if _, err := s.DB.Exec("UPDATE idea_candidates SET status='rejected' WHERE candidate_id=?", id); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := registry.ReserveIdeaCandidate(ctx, "source", "expand"); !errors.Is(err, ErrConflict) {
		t.Fatalf("sixth candidate allowed: %v", err)
	}
	var count int
	if err := s.DB.QueryRow("SELECT candidate_count FROM ideation_directions WHERE run_id='source' AND direction='expand'").Scan(&count); err != nil || count != 5 {
		t.Fatalf("allowance counter lost: %d %v", count, err)
	}
}

func TestParityCandidatePublicationCommitsIdeaAndDirectionTogether(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	content := parityIdea(t, s)
	if _, err := s.DB.Exec(queuedCandidateInsertSQL); err != nil {
		t.Fatal(err)
	}
	registry, ok := any(s).(interface {
		CompleteIdeaCandidate(context.Context, string, *model.Idea, string) error
	})
	if !ok {
		t.Fatal("accepted directions cannot be published independently and atomically")
	}
	id, _, err := s.ReserveIdeaCandidate(ctx, "source", "expand")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(content)
	var idea model.Idea
	if err := json.Unmarshal(raw, &idea); err != nil {
		t.Fatal(err)
	}
	idea.ID = id
	idea.Components = []string{"billing"}
	lease, err := s.Claim(ctx, testGenerationLeaseKey, "owner", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	ctx = WithLeaseFence(ctx, testGenerationLeaseKey, lease)
	candidate := model.Direction{
		ID: id, ProjectID: "p", Category: "expand", Title: idea.Title,
		IdeaFields: &model.IdeaDraft{What: idea.What, Why: idea.Why, Where: idea.Where, HowItHelps: idea.HowItHelps},
		Problem:    idea.Why, Description: idea.HowItHelps, Components: []string{"billing"},
	}
	if err := s.RecordGeneratedIdeaCandidates(ctx, map[string]model.Direction{id: candidate}); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordIdeaCandidateNovelty(ctx, id, "distinct", "legacy-cache"); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordLocalIdeaSimilarity(ctx, id, 0, ""); err != nil {
		t.Fatal(err)
	}
	if err := registry.CompleteIdeaCandidate(ctx, id, &idea, ""); err != nil {
		t.Fatal(err)
	}
	var status, linked string
	if err := s.DB.QueryRow("SELECT status,idea_id FROM ideation_directions WHERE run_id='source' AND direction='expand'").Scan(&status, &linked); err != nil || status != "completed" || linked != id {
		t.Fatalf("direction/idea handoff missing: %s %s %v", status, linked, err)
	}
	record, err := s.Get(ctx, "ideas", id)
	if err != nil {
		t.Fatal(err)
	}
	draft, err := Decode[model.Idea](record)
	if err != nil || draft.NoveltyMethod != model.IdeaExactFingerprintMethod || draft.NoveltyOutcome != "unavailable" || draft.DecisionStatus != "draft" {
		t.Fatalf("missing comparable content should retain an explicitly unchecked draft: %+v, %v", draft, err)
	}
	if _, _, err := s.ReserveIdeaCandidate(ctx, "source", "expand"); !errors.Is(err, ErrConflict) {
		t.Fatalf("accepted direction regenerated: %v", err)
	}
}

func TestLocalIdeaSimilarityRejectsBadScoresAndRequiresGenerationFence(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	parityIdea(t, s)
	if _, err := s.DB.Exec(queuedCandidateInsertSQL); err != nil {
		t.Fatal(err)
	}
	lease, err := s.Claim(ctx, testGenerationLeaseKey, "owner", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	fenced := WithLeaseFence(ctx, testGenerationLeaseKey, lease)
	id, _, err := s.ReserveIdeaCandidate(fenced, "source", "expand")
	if err != nil {
		t.Fatal(err)
	}
	candidate := model.Direction{ID: id, ProjectID: "p", Category: "expand", Title: localSimilarityTestTitle}
	if err := s.RecordGeneratedIdeaCandidates(fenced, map[string]model.Direction{id: candidate}); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordLocalIdeaSimilarity(ctx, id, 0, ""); !errors.Is(err, ErrLeased) {
		t.Fatalf("similarity write without generation fence: %v", err)
	}
	for _, score := range []float64{-1.01, 1.01, math.NaN(), math.Inf(1)} {
		if err := s.RecordLocalIdeaSimilarity(fenced, id, score, ""); !errors.Is(err, ErrConflict) {
			t.Fatalf("invalid score %v was accepted: %v", score, err)
		}
	}
	if err := s.RecordLocalIdeaSimilarity(fenced, id, 0, ""); err != nil {
		t.Fatalf("valid local score rejected: %v", err)
	}
	if err := s.Release(ctx, testGenerationLeaseKey, "owner", lease.Fence); err != nil {
		t.Fatal(err)
	}
	newLease, err := s.Claim(ctx, testGenerationLeaseKey, "new-owner", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	newCtx := WithLeaseFence(ctx, testGenerationLeaseKey, newLease)
	idea := model.Idea{ID: id, ProjectID: "p", RunID: "source", Direction: "expand", Title: candidate.Title, What: candidate.Title, DecisionStatus: "draft"}
	if published, err := s.PublishIdeaCandidate(newCtx, id, idea); !errors.Is(err, ErrConflict) || published {
		t.Fatalf("receipt from old generation fence published under new owner: published=%v err=%v", published, err)
	}
}

func TestLocalIdeaSimilarityReceiptRejectsChangedHistory(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	previous := parityIdea(t, s)
	if err := s.Put(ctx, "ideas", "i", previous, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(queuedCandidateInsertSQL); err != nil {
		t.Fatal(err)
	}
	lease, err := s.Claim(ctx, testGenerationLeaseKey, "owner", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	ctx = WithLeaseFence(ctx, testGenerationLeaseKey, lease)
	id, _, err := s.ReserveIdeaCandidate(ctx, "source", "expand")
	if err != nil {
		t.Fatal(err)
	}
	candidate := model.Direction{ID: id, ProjectID: "p", Category: "expand", Title: localSimilarityTestTitle}
	if err := s.RecordGeneratedIdeaCandidates(ctx, map[string]model.Direction{id: candidate}); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordLocalIdeaSimilarity(ctx, id, 0, ""); err != nil {
		t.Fatal(err)
	}
	previous["what"] = "Edited prior idea"
	previous["how_it_helps"] = "Changed how it helps"
	if err := s.Put(ctx, "ideas", "i", previous, 1); err != nil {
		t.Fatal(err)
	}
	idea := model.Idea{ID: id, ProjectID: "p", RunID: "source", Direction: "expand", Title: candidate.Title, What: candidate.Title, DecisionStatus: "draft"}
	if published, err := s.PublishIdeaCandidate(ctx, id, idea); !errors.Is(err, ErrConflict) || published {
		t.Fatalf("receipt survived project history change: published=%v err=%v", published, err)
	}
}

func TestLocalIdeaSimilarityAcceptsFrozenSiblingFromSameRun(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	parityIdea(t, s)
	if _, err := s.DB.Exec(queuedCandidateInsertSQL); err != nil {
		t.Fatal(err)
	}
	lease, err := s.Claim(ctx, testGenerationLeaseKey, "owner", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	ctx = WithLeaseFence(ctx, testGenerationLeaseKey, lease)
	id, _, err := s.ReserveIdeaCandidate(ctx, "source", "expand")
	if err != nil {
		t.Fatal(err)
	}
	candidate := model.Direction{ID: id, ProjectID: "p", Category: "expand", Title: localSimilarityTestTitle}
	if err := s.RecordGeneratedIdeaCandidates(ctx, map[string]model.Direction{id: candidate}); err != nil {
		t.Fatal(err)
	}
	sibling := model.Direction{ID: "sibling-id", ProjectID: "p", Category: "optimize", Title: "Optimize exports"}
	raw, err := json.Marshal(sibling)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`INSERT INTO idea_candidates(candidate_id,run_id,direction,ordinal,status,fingerprint,content)
		VALUES('sibling-id','source','optimize',1,'generated',?,?)`, model.Fingerprint(raw), string(raw)); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordLocalIdeaSimilarity(ctx, id, 0.8, sibling.ID); err != nil {
		t.Fatalf("same-run frozen sibling could not be used as nearest match: %v", err)
	}
	var reason string
	if err := s.DB.QueryRow("SELECT reason FROM idea_candidates WHERE candidate_id=?", id).Scan(&reason); err != nil {
		t.Fatal(err)
	}
	var receipt ideaCandidateSimilarity
	if err := json.Unmarshal([]byte(strings.TrimPrefix(reason, ideaCandidateSimilarityPrefix)), &receipt); err != nil || receipt.MatchID != sibling.ID || receipt.MaximumScore == nil || *receipt.MaximumScore != 0.8 {
		t.Fatalf("sibling match not retained in local receipt: %+v %v", receipt, err)
	}
}

func TestGeneratedIdeaCandidateCannotPublishWithoutFreshLocalSimilarity(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	parityIdea(t, s)
	if _, err := s.DB.Exec(queuedCandidateInsertSQL); err != nil {
		t.Fatal(err)
	}
	lease, err := s.Claim(ctx, testGenerationLeaseKey, "owner", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	ctx = WithLeaseFence(ctx, testGenerationLeaseKey, lease)
	id, _, err := s.ReserveIdeaCandidate(ctx, "source", "expand")
	if err != nil {
		t.Fatal(err)
	}
	candidate := model.Direction{
		ID: id, ProjectID: "p", Category: "expand", Title: "Export invoices",
		Problem: "Keep accounting accurate", Description: "Review totals", Components: []string{"billing"},
		Mechanism: "Create monthly invoice exports",
	}
	if err := s.RecordGeneratedIdeaCandidates(ctx, map[string]model.Direction{id: candidate}); err != nil {
		t.Fatal(err)
	}
	idea := model.Idea{
		ID: id, ProjectID: "p", RunID: "source", Direction: "expand", Title: candidate.Title,
		What: candidate.Title, Why: candidate.Problem, Where: "billing", HowItHelps: candidate.Description,
		Mechanism: candidate.Mechanism, Components: candidate.Components, DecisionStatus: "draft",
	}
	if published, err := s.PublishIdeaCandidate(ctx, id, idea); !errors.Is(err, ErrConflict) || published {
		t.Fatalf("generated candidate published without local similarity: published=%v err=%v", published, err)
	}
	var status string
	if err := s.DB.QueryRow("SELECT status FROM idea_candidates WHERE candidate_id=?", id).Scan(&status); err != nil || status != "generated" {
		t.Fatalf("missing similarity changed reserved candidate: status=%q err=%v", status, err)
	}
	if _, err := s.DB.Exec("UPDATE idea_candidates SET status='generating' WHERE candidate_id=?", id); err != nil {
		t.Fatal(err)
	}
	if err := s.CompleteIdeaCandidate(ctx, id, &idea, ""); !errors.Is(err, ErrConflict) {
		t.Fatalf("legacy completion bypassed local similarity for generating row: %v", err)
	}
}

func TestParityIdeationRunCannotMoveBetweenProjects(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	op := model.Operation{Kind: "ideation", Subject: "p", Stage: "running", StartedAt: "now"}
	if err := s.Put(ctx, "operations", "run", op, 0); err != nil {
		t.Fatal(err)
	}
	op.Subject = "another-project"
	if err := s.Put(ctx, "operations", "run", op, 1); !errors.Is(err, ErrConflict) {
		t.Fatalf("source run changed project: %v", err)
	}
}

func TestParityPausedIdeationCannotPublishOrRecordFalseDuplicate(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	parityIdea(t, s)
	if _, err := s.DB.Exec(queuedCandidateInsertSQL); err != nil {
		t.Fatal(err)
	}
	id, _, err := s.ReserveIdeaCandidate(ctx, "source", "expand")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec("UPDATE ideation_runs SET status='paused' WHERE run_id='source'"); err != nil {
		t.Fatal(err)
	}
	if err := s.CompleteIdeaCandidate(ctx, id, nil, "similar"); !errors.Is(err, ErrConflict) {
		t.Fatalf("paused generation manufactured duplicate verdict: %v", err)
	}
	var status string
	if err := s.DB.QueryRow("SELECT status FROM idea_candidates WHERE candidate_id=?", id).Scan(&status); err != nil || status != "generating" {
		t.Fatalf("paused result changed candidate history: %s %v", status, err)
	}
}
