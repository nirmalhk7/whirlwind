package workflow

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"whirlwind/internal/minilm"
	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

const (
	recoveryComponentPath  = "internal/recovery"
	recoveryMechanism      = "Recreate unfinished operations from persisted state."
	earlierDecision        = "Earlier decision"
	recoveryRestartProblem = "Interrupted jobs can remain lost after a restart."
	recoveryRestoreTitle   = "Restore abandoned work"
	localSimilarityLease   = "generation:"
	localSimilarityRunDate = "2026-12-15"
)

func TestLocalSimilarityRealModelSmoke(t *testing.T) {
	if os.Getenv("WHIRLWIND_MINILM_REAL_SMOKE") != "1" {
		t.Skip("set WHIRLWIND_MINILM_REAL_SMOKE=1 to exercise the installed local model")
	}
	prepared := prepareNoveltyTest(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	prepared.engine.IdeaEmbedder = minilm.Embed

	prior := model.Proposal{
		ID: "real-smoke-prior-recovery", ProjectID: prepared.project.ID, Category: "expand",
		Title:       "Restore interrupted work after restart",
		Problem:     "Jobs abandoned by a restart are lost instead of resuming.",
		Description: "Resume saved operations reliably after an interruption.",
		Mechanism:   recoveryMechanism,
		Components:  []string{recoveryComponentPath}, Status: "rejected",
	}
	if err := prepared.engine.Store.RecordProposalRejection(ctx, prior, earlierDecision); err != nil {
		t.Fatal(err)
	}

	paraphrase := semanticCandidate(pinnedNoveltySnapshot(), prepared.project.ID)
	paraphrase.Title = "Resume interrupted jobs after a restart"
	paraphrase.Problem = "Work can disappear when a process stops before the job completes."
	paraphrase.Description = "Continue saved operations after the service comes back."
	paraphrase.Mechanism = "Recover unfinished work from its persisted state."

	distinct := semanticCandidate(pinnedNoveltySnapshot(), prepared.project.ID)
	distinct.Category = "simplify"
	distinct.Title = "Prune completed recovery checkpoints"
	distinct.Problem = "Persisted checkpoints accumulate after jobs finish and consume storage."
	distinct.Description = "Release checkpoint storage after successful recovery."
	distinct.Mechanism = "Delete the checkpoint record after the restored operation commits successfully."

	accepted, err := prepared.engine.filterDirectionCandidates(ctx,
		directionGenerationRequest{project: prepared.project, snapshot: pinnedNoveltySnapshot()},
		[]model.Direction{paraphrase, distinct}, newCandidateValidationState(nil))
	if err != nil {
		t.Fatalf("real local model similarity check failed: %v", err)
	}
	if len(accepted) != 1 || accepted[0].Title != distinct.Title {
		diagnostic, historyErr := prepared.engine.Store.CompleteProposalHistory(ctx, prepared.project.ID)
		t.Fatalf("real model did not block paraphrase and retain distinct idea: accepted=%+v history=%+v history_error=%v", accepted, diagnostic, historyErr)
	}
	history, err := prepared.engine.Store.CompleteProposalHistory(ctx, prepared.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, proposal := range history {
		if proposal.ID == "" || !strings.Contains(proposal.RejectionReason, "local cosine similarity") {
			continue
		}
		t.Logf("%s cosine score: %s", minilm.ModelID, proposal.RejectionReason)
		return
	}
	t.Fatal("real-model duplicate decision did not retain its measured cosine score")
}

func TestLocalSimilarityRejectsPriorParaphraseAcrossDirections(t *testing.T) {
	prepared := prepareNoveltyTest(t, nil)
	ctx := context.Background()
	prior := model.Proposal{
		ID: "earlier-recovery", ProjectID: prepared.project.ID, Category: "expand",
		Title: recoveryRestoreTitle, Problem: recoveryRestartProblem,
		Mechanism: recoveryMechanism, Components: []string{recoveryComponentPath},
		Status: "rejected",
	}
	if err := prepared.engine.Store.RecordProposalRejection(ctx, prior, earlierDecision); err != nil {
		t.Fatal(err)
	}
	var calls [][]string
	prepared.engine.IdeaEmbedder = func(_ context.Context, texts []string) ([][]float64, error) {
		calls = append(calls, append([]string(nil), texts...))
		return repeatedIdeaVector(len(texts), 1, 0), nil
	}
	candidate := semanticCandidate(pinnedNoveltySnapshot(), prepared.project.ID)
	if candidate.Problem == prior.Problem || candidate.Mechanism == prior.Mechanism {
		t.Fatal("fixture must be a paraphrase rather than an exact-match duplicate")
	}
	accepted, err := prepared.engine.filterDirectionCandidates(ctx,
		directionGenerationRequest{project: prepared.project, snapshot: pinnedNoveltySnapshot()},
		[]model.Direction{candidate}, newCandidateValidationState(nil))
	if err != nil {
		t.Fatalf("local similarity check failed: %v", err)
	}
	if len(accepted) != 0 {
		t.Fatalf("high-similarity prior idea from another direction was published: %+v", accepted)
	}
	if len(calls) != 1 || len(calls[0]) < 2 {
		t.Fatalf("candidate and complete prior history were not embedded together: calls=%v", calls)
	}
	history, err := prepared.engine.Store.CompleteProposalHistory(ctx, prepared.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	retained := false
	for _, proposal := range history {
		retained = retained || strings.Contains(proposal.RejectionReason, "cosine")
	}
	if !retained {
		t.Fatalf("similarity rejection reason was not retained: %+v", history)
	}
}

func TestLocalSimilarityAcceptsOrthogonalPrior(t *testing.T) {
	prepared, candidate := localSimilarityFixture(t)
	ctx := context.Background()
	if err := prepared.engine.Store.RecordProposalRejection(ctx, paraphrasedRecoveryProposal(prepared.project.ID), earlierDecision); err != nil {
		t.Fatal(err)
	}
	prepared.engine.IdeaEmbedder = func(_ context.Context, texts []string) ([][]float64, error) {
		vectors := repeatedIdeaVector(len(texts), 0, 1)
		vectors[0][0], vectors[0][1] = 1, 0
		return vectors, nil
	}
	accepted, err := prepared.engine.filterDirectionCandidates(ctx,
		directionGenerationRequest{project: prepared.project, snapshot: pinnedNoveltySnapshot()},
		[]model.Direction{candidate}, newCandidateValidationState(nil))
	if err != nil || len(accepted) != 1 {
		t.Fatalf("zero-cosine prior suppressed a distinct candidate: candidates=%v err=%v", accepted, err)
	}
}

func TestLocalSimilarityRejectsAtCutoffAndAllowsBelowIt(t *testing.T) {
	for _, tc := range []struct {
		score    float64
		accepted bool
	}{{score: 0.75, accepted: false}, {score: 0.749, accepted: true}} {
		t.Run(fmt.Sprintf("cosine_%.3f", tc.score), func(t *testing.T) {
			prepared, candidate := localSimilarityFixture(t)
			if err := prepared.engine.Store.RecordProposalRejection(context.Background(), paraphrasedRecoveryProposal(prepared.project.ID), earlierDecision); err != nil {
				t.Fatal(err)
			}
			prepared.engine.IdeaEmbedder = func(_ context.Context, texts []string) ([][]float64, error) {
				vectors := repeatedIdeaVector(len(texts), 0, 1)
				vectors[0][0] = 1
				vectors[0][1] = 0
				vectors[1][0] = tc.score
				vectors[1][1] = math.Sqrt(1 - tc.score*tc.score)
				return vectors, nil
			}
			accepted, err := prepared.engine.filterDirectionCandidates(context.Background(),
				directionGenerationRequest{project: prepared.project, snapshot: pinnedNoveltySnapshot()},
				[]model.Direction{candidate}, newCandidateValidationState(nil))
			if err != nil || (len(accepted) == 1) != tc.accepted {
				t.Fatalf("cosine %.3f accepted=%v, want %v; err=%v", tc.score, len(accepted) == 1, tc.accepted, err)
			}
		})
	}
}

func TestLocalSimilarityIncludesPersistedIdeaAndKeepsProjectIsolation(t *testing.T) {
	prepared, candidate := localSimilarityFixture(t)
	ctx := context.Background()
	if _, err := prepared.engine.Store.DB.ExecContext(ctx, "INSERT INTO ideation_runs(run_id,project_id,status,created_at) VALUES(?,?,?,?)", "prior-run", prepared.project.ID, "completed", "2026-12-14T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	prior := model.Idea{
		ID: "prior-draft", ProjectID: prepared.project.ID, RunID: "prior-run", Direction: "expand",
		Title: recoveryRestoreTitle, What: "Resume interrupted operations", Why: recoveryRestartProblem,
		Where: recoveryComponentPath, HowItHelps: "Recover persisted work", Mechanism: recoveryMechanism,
		Components: []string{recoveryComponentPath}, DecisionStatus: "draft", NoveltyMethod: "not_checked", NoveltyOutcome: "deferred",
	}
	if err := prepared.engine.Store.Put(ctx, "ideas", prior.ID, prior, 0); err != nil {
		t.Fatal(err)
	}
	foreign := paraphrasedRecoveryProposal("other-project")
	foreign.ID = "other-project-proposal"
	if err := prepared.engine.Store.RecordProposalRejection(ctx, foreign, "Other project history"); err != nil {
		t.Fatal(err)
	}
	var got []string
	prepared.engine.IdeaEmbedder = func(_ context.Context, texts []string) ([][]float64, error) {
		got = append([]string(nil), texts...)
		return repeatedIdeaVector(len(texts), 1, 0), nil
	}
	accepted, err := prepared.engine.filterDirectionCandidates(ctx,
		directionGenerationRequest{project: prepared.project, snapshot: pinnedNoveltySnapshot()},
		[]model.Direction{candidate}, newCandidateValidationState(nil))
	if err != nil || len(accepted) != 0 {
		t.Fatalf("prior same-project idea did not block candidate: candidates=%v err=%v", accepted, err)
	}
	if len(got) != 3 || strings.Contains(strings.Join(got, "\n"), "other-project") {
		t.Fatalf("local scoring did not include only project history: %v", got)
	}
}

func TestLocalSimilarityUnavailableModelFailsClosed(t *testing.T) {
	prepared, candidate := localSimilarityFixture(t)
	prepared.engine.IdeaEmbedder = func(context.Context, []string) ([][]float64, error) {
		return nil, errors.New("local model files missing")
	}
	accepted, err := prepared.engine.filterDirectionCandidates(context.Background(),
		directionGenerationRequest{project: prepared.project, snapshot: pinnedNoveltySnapshot()},
		[]model.Direction{candidate}, newCandidateValidationState(nil))
	if err == nil || len(accepted) != 0 || !strings.Contains(strings.ToLower(err.Error()), "local") {
		t.Fatalf("unavailable required local model did not block generation actionably: candidates=%v err=%v", accepted, err)
	}
}

func TestDurableIdeationPublishesAssessedCandidateWhenMiniLMIsAbsent(t *testing.T) {
	prepared, ctx, request, candidate, _ := durableAbsentModelCandidate(t)
	accepted, err := prepared.engine.filterDirectionCandidates(ctx, request, []model.Direction{candidate}, newCandidateValidationState(nil))
	if err != nil || len(accepted) != 1 {
		t.Fatalf("candidate was blocked although the default MiniLM model is absent: accepted=%v err=%v", accepted, err)
	}
	published, err := prepared.engine.publishDirectionCandidates(ctx, request, accepted)
	if err != nil || len(published) != 1 {
		t.Fatalf("assessed candidate did not publish without MiniLM: ideas=%v err=%v", published, err)
	}
	var reason string
	if err := prepared.engine.Store.DB.QueryRowContext(ctx, "SELECT reason FROM idea_candidates WHERE candidate_id=?", candidate.ID).Scan(&reason); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(reason, "skipped_reason") || !strings.Contains(reason, "model") || strings.Contains(reason, "maximum_score") {
		t.Fatalf("missing-model check was not recorded as an explicit skip: %q", reason)
	}
}

func TestDurableIdeationRejectsExactDuplicateWhenMiniLMIsAbsent(t *testing.T) {
	prepared, ctx, request, candidate, _ := durableAbsentModelCandidate(t)
	prior := model.Proposal{ID: "same-exact-idea", ProjectID: prepared.project.ID, Category: "expand", Status: "rejected", Title: candidate.Title, Problem: candidate.Problem, Description: candidate.Description, Mechanism: candidate.Mechanism, Components: candidate.Components, IdeaFields: candidate.IdeaFields}
	prior.Fingerprint = model.ProposalFingerprint(prior.ProjectID, candidate.Problem, candidate.Mechanism, candidate.Components)
	if err := prepared.engine.Store.RecordProposalRejection(ctx, prior, "earlier assessment"); err != nil {
		t.Fatal(err)
	}
	accepted, err := prepared.engine.filterDirectionCandidates(ctx, request, []model.Direction{candidate}, newCandidateValidationState(nil))
	if err != nil || len(accepted) != 1 {
		t.Fatalf("exact duplicate fixture did not reach publication: accepted=%v err=%v", accepted, err)
	}
	published, err := prepared.engine.publishDirectionCandidates(ctx, request, accepted)
	if err != nil || len(published) != 0 {
		t.Fatalf("exact duplicate bypassed the publication check: ideas=%v err=%v", published, err)
	}
}

func TestDurableIdeationInvalidatesSkippedReceiptWhenMiniLMAppears(t *testing.T) {
	prepared, ctx, request, candidate, home := durableAbsentModelCandidate(t)
	accepted, err := prepared.engine.filterDirectionCandidates(ctx, request, []model.Direction{candidate}, newCandidateValidationState(nil))
	if err != nil || len(accepted) != 1 {
		t.Fatalf("absent-model candidate was not accepted for exact publication checks: accepted=%v err=%v", accepted, err)
	}
	modelDir := filepath.Join(home, ".whirlwind", "models", minilm.ModelID)
	if err := os.MkdirAll(modelDir, 0700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(modelDir); err != nil {
			t.Errorf("remove temporary MiniLM directory: %v", err)
		}
	})
	published, err := prepared.engine.publishDirectionCandidates(ctx, request, accepted)
	if err == nil || len(published) != 0 {
		t.Fatalf("skipped receipt remained valid after MiniLM appeared: ideas=%v err=%v", published, err)
	}
}

func TestDurableIdeationRequiresAssessmentWhenMiniLMIsAbsent(t *testing.T) {
	prepared, _, _, candidate, _ := durableAbsentModelCandidate(t)
	candidate.ImplementationState = ""
	candidate.ImplementationExplanation = ""
	candidate.ImplementationCitations = nil
	accepted, err := prepared.engine.filterDirectionCandidates(context.Background(),
		directionGenerationRequest{project: prepared.project, snapshot: pinnedNoveltySnapshot()}, []model.Direction{candidate}, newCandidateValidationState(nil))
	if err != nil || len(accepted) != 0 {
		t.Fatalf("missing assessment bypassed validation while MiniLM was absent: accepted=%v err=%v", accepted, err)
	}
}

func durableAbsentModelCandidate(t *testing.T) (noveltyTestFixture, context.Context, directionGenerationRequest, model.Direction, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	prepared, candidate := localSimilarityFixture(t)
	ctx, request, candidate, _ := prepareLocalSimilarityPublication(t, prepared, candidate, candidate)
	prepared.engine.IdeaEmbedder = nil
	return prepared, ctx, request, candidate, home
}

func TestLocalSimilarityInvalidVectorsFailClosed(t *testing.T) {
	for _, tc := range []struct {
		name string
		make func(int) [][]float64
	}{
		{name: "count mismatch", make: func(int) [][]float64 { return [][]float64{{1, 0}} }},
		{name: "wrong dimension", make: func(count int) [][]float64 { return repeatedIdeaVector(count, 1, 0) }},
		{name: "nonfinite", make: func(count int) [][]float64 {
			vectors := repeatedIdeaVector(count, 1, 0)
			vectors[0][0] = math.NaN()
			return vectors
		}},
		{name: "infinite", make: func(count int) [][]float64 {
			vectors := repeatedIdeaVector(count, 1, 0)
			vectors[0][0] = math.Inf(1)
			return vectors
		}},
		{name: "zero vector", make: func(count int) [][]float64 { return repeatedIdeaVector(count, 0, 0) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prepared, candidate := localSimilarityFixture(t)
			if err := prepared.engine.Store.RecordProposalRejection(context.Background(), paraphrasedRecoveryProposal(prepared.project.ID), earlierDecision); err != nil {
				t.Fatal(err)
			}
			prepared.engine.IdeaEmbedder = func(_ context.Context, texts []string) ([][]float64, error) {
				vectors := tc.make(len(texts))
				if tc.name == "wrong dimension" {
					vectors = repeatedMiniLMVector(len(texts), 383)
				}
				return vectors, nil
			}
			accepted, err := prepared.engine.filterDirectionCandidates(context.Background(),
				directionGenerationRequest{project: prepared.project, snapshot: pinnedNoveltySnapshot()},
				[]model.Direction{candidate}, newCandidateValidationState(nil))
			if err == nil || len(accepted) != 0 {
				t.Fatalf("invalid local vectors did not fail closed: candidates=%v err=%v", accepted, err)
			}
		})
	}
}

func TestLocalSimilarityBlocksDuplicateSiblingAndBatchesMoreThanModelLimit(t *testing.T) {
	prepared, candidate := localSimilarityFixture(t)
	sibling := candidate
	sibling.ID, sibling.Category = "", "optimize"
	var batchSizes []int
	prepared.engine.IdeaEmbedder = func(_ context.Context, texts []string) ([][]float64, error) {
		batchSizes = append(batchSizes, len(texts))
		vectors := repeatedMiniLMVector(len(texts), 384)
		for index, text := range texts {
			if strings.Contains(text, "Webhook completion alerts") {
				vectors[index] = append([]float64(nil), repeatedIdeaVector(1, 0, 1)[0]...)
			}
		}
		return vectors, nil
	}
	accepted, err := prepared.engine.filterDirectionCandidates(context.Background(),
		directionGenerationRequest{project: prepared.project, snapshot: pinnedNoveltySnapshot()},
		[]model.Direction{candidate, sibling}, newCandidateValidationState(nil))
	if err != nil || len(accepted) != 1 {
		t.Fatalf("duplicate sibling was not filtered: candidates=%v err=%v", accepted, err)
	}
	if len(batchSizes) != 1 || batchSizes[0] != 3 {
		t.Fatalf("batch siblings were embedded separately: batch sizes=%v", batchSizes)
	}

	prepared, candidate = localSimilarityFixture(t)
	for n := range 40 {
		prior := paraphrasedRecoveryProposal(prepared.project.ID)
		prior.ID = fmt.Sprintf("prior-%02d", n)
		prior.Problem = fmt.Sprintf("%s %d", prior.Problem, n)
		if err := prepared.engine.Store.RecordProposalRejection(context.Background(), prior, earlierDecision); err != nil {
			t.Fatal(err)
		}
	}
	batchSizes = nil
	prepared.engine.IdeaEmbedder = func(_ context.Context, texts []string) ([][]float64, error) {
		batchSizes = append(batchSizes, len(texts))
		return repeatedMiniLMVector(len(texts), 384), nil
	}
	_, err = prepared.engine.filterDirectionCandidates(context.Background(),
		directionGenerationRequest{project: prepared.project, snapshot: pinnedNoveltySnapshot()},
		[]model.Direction{candidate}, newCandidateValidationState(nil))
	if err != nil {
		t.Fatal(err)
	}
	if len(batchSizes) != 2 || batchSizes[0] != 32 || batchSizes[1] != 10 {
		t.Fatalf("history was not chunked into the local model batch limit: sizes=%v", batchSizes)
	}
}

func TestLocalSimilarityReceiptSurvivesRejectedSiblingHistoryWrites(t *testing.T) {
	prepared, first := localSimilarityFixture(t)
	second := first
	ctx, request, first, second := prepareLocalSimilarityPublication(t, prepared, first, second)
	prepared.engine.IdeaEmbedder = func(_ context.Context, texts []string) ([][]float64, error) {
		vectors := repeatedIdeaVector(len(texts), 1, 0)
		for index, text := range texts {
			if strings.Contains(text, "Webhook completion alerts") {
				vectors[index][0], vectors[index][1] = 0, 1
			}
		}
		return vectors, nil
	}
	accepted, err := prepared.engine.filterDirectionCandidates(ctx, request, []model.Direction{first, second}, newCandidateValidationState(nil))
	if err != nil || len(accepted) != 1 {
		t.Fatalf("batch similarity filter did not retain only the distinct slot: candidates=%v err=%v", accepted, err)
	}
	published, err := prepared.engine.publishDirectionCandidates(ctx, request, accepted)
	if err != nil || len(published) != 1 {
		t.Fatalf("a rejected sibling invalidated the surviving publication receipt: ideas=%v err=%v", published, err)
	}
}

func prepareLocalSimilarityPublication(t *testing.T, prepared noveltyTestFixture, first, second model.Direction) (context.Context, directionGenerationRequest, model.Direction, model.Direction) {
	t.Helper()
	ctx := context.Background()
	_, _, snapshot, _, err := prepared.engine.prepareDiscovery(ctx, prepared.project)
	if err != nil {
		t.Fatal(err)
	}
	projectRecord, err := prepared.engine.Store.Get(ctx, "projects", prepared.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	leaseName := localSimilarityLease + prepared.project.ID
	lease, err := prepared.engine.Store.Claim(ctx, leaseName, "local-similarity-test", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if releaseErr := prepared.engine.Store.Release(context.Background(), leaseName, "local-similarity-test", lease.Fence); releaseErr != nil {
			t.Errorf("release generation lease: %v", releaseErr)
		}
	})
	ctx = store.WithLeaseFence(ctx, leaseName, lease)
	ctx, finish, err := prepared.engine.ensureIdeationOperation(ctx, prepared.project, localSimilarityRunDate, projectRecord.Version)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if finishErr := finish(nil); finishErr != nil {
			t.Errorf("finish local similarity operation: %v", finishErr)
		}
	})
	if err := prepared.engine.pinIdeationRunIdentity(ctx, prepared.project); err != nil {
		t.Fatal(err)
	}
	candidateIDs, err := prepared.engine.reserveDirectionCandidates(ctx, operationID(ctx), nil)
	if err != nil {
		t.Fatal(err)
	}
	first.ID, first.Category = candidateIDs["harden"], "harden"
	second.ID, second.Category = candidateIDs["optimize"], "optimize"
	setFixtureImplementationAssessment(t, prepared.project.Path, &first)
	setFixtureImplementationAssessment(t, prepared.project.Path, &second)
	if err := prepared.engine.Store.RecordGeneratedIdeaCandidates(ctx, map[string]model.Direction{first.ID: first, second.ID: second}); err != nil {
		t.Fatal(err)
	}
	request := directionGenerationRequest{project: prepared.project, snapshot: snapshot, runID: operationID(ctx), candidateIDs: candidateIDs}
	return ctx, request, first, second
}

func localSimilarityFixture(t *testing.T) (noveltyTestFixture, model.Direction) {
	t.Helper()
	prepared := prepareNoveltyTest(t, nil)
	return prepared, semanticCandidate(pinnedNoveltySnapshot(), prepared.project.ID)
}

func paraphrasedRecoveryProposal(projectID string) model.Proposal {
	return model.Proposal{
		ID: "earlier-recovery", ProjectID: projectID, Category: "expand", Status: "rejected",
		Title: recoveryRestoreTitle, Problem: recoveryRestartProblem,
		Mechanism: recoveryMechanism, Components: []string{recoveryComponentPath},
	}
}

func repeatedIdeaVector(count int, first, second float64) [][]float64 {
	vectors := make([][]float64, count)
	for index := range vectors {
		vectors[index] = make([]float64, 384)
		vectors[index][0], vectors[index][1] = first, second
	}
	return vectors
}

func repeatedMiniLMVector(count, dimensions int) [][]float64 {
	vectors := make([][]float64, count)
	for index := range vectors {
		vectors[index] = make([]float64, dimensions)
		if dimensions > 0 {
			vectors[index][0] = 1
		}
	}
	return vectors
}
