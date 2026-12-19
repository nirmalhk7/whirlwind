package workflow

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

const pinnedNoveltyRevision = "pinned-revision"

func TestIdeationScheduleAcceptsLegacySemanticNoveltySettings(t *testing.T) {
	var schedule IdeationSchedule
	if err := json.Unmarshal([]byte(`{"semantic_novelty":true,"semantic_novelty_embeddings":{"proj":{"endpoint":"https://operator.example/embed","model":"embed-v1","enabled":true}},"cron":""}`), &schedule); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(schedule)
	if err != nil || !strings.Contains(string(raw), `"semantic_novelty":true`) || !strings.Contains(string(raw), `"semantic_novelty_embeddings":{"proj":`) {
		t.Fatalf("legacy semantic settings did not round trip: %s %v", raw, err)
	}
}

func TestLegacySemanticNoveltyFlagNeverCallsRemoteAndLocalGateStillBlocks(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(map[bool]string{false: "disabled", true: "enabled"}[enabled], func(t *testing.T) {
			remoteCalls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				remoteCalls++
				_, _ = w.Write([]byte(`{"data":[]}`))
			}))
			defer server.Close()
			prepared := prepareNoveltyTest(t, nil)
			ctx := context.Background()
			configureSemanticNovelty(t, ctx, prepared.engine, &prepared.project, server.URL, enabled)
			prior := model.Proposal{ID: "prior", ProjectID: prepared.project.ID, Category: "expand", Problem: "Older recovery failure", Mechanism: "Restore an interrupted operation", Components: []string{"internal/recovery"}, Title: "Prior recovery proposal"}
			if err := prepared.engine.Store.RecordProposalRejection(ctx, prior, "Previously assessed"); err != nil {
				t.Fatal(err)
			}
			prepared.engine.IdeaEmbedder = func(_ context.Context, texts []string) ([][]float64, error) {
				return repeatedIdeaVector(len(texts), 1, 0), nil
			}
			snapshot := pinnedNoveltySnapshot()
			candidate := semanticCandidate(snapshot, prepared.project.ID)
			filtered, err := prepared.engine.filterDirectionCandidates(ctx, directionGenerationRequest{project: prepared.project, snapshot: snapshot}, []model.Direction{candidate}, newCandidateValidationState(nil))
			if err != nil || len(filtered) != 0 || remoteCalls != 0 {
				t.Fatalf("legacy flag bypassed local check or contacted remote: accepted=%v remote=%d err=%v", filtered, remoteCalls, err)
			}
		})
	}
}

func configureSemanticNovelty(t *testing.T, ctx context.Context, engine *Engine, project *model.Project, endpoint string, enabled bool) {
	t.Helper()
	record, err := engine.Store.Get(ctx, "settings", "global")
	if err != nil {
		t.Fatal(err)
	}
	settings, err := store.Decode[Settings](record)
	if err != nil {
		t.Fatal(err)
	}
	settings.Ideation.SemanticNovelty = enabled
	settings.Ideation.SemanticNoveltyEmbeddings = map[string]model.Embeddings{project.ID: {Endpoint: endpoint, Model: "fixture", Enabled: true}}
	if err := engine.Store.Put(ctx, "settings", "global", settings, record.Version); err != nil {
		t.Fatal(err)
	}
}

func pinnedNoveltySnapshot() discoverySnapshot {
	return discoverySnapshot{
		Commit:   pinnedNoveltyRevision,
		Evidence: []model.EvidenceRef{{Kind: "code", Ref: ".whirlwind.yaml", Revision: pinnedNoveltyRevision}},
		implementationContext: ideationRepositoryContext{
			Sources: []ideationRepositorySource{{Path: "internal/recovery.go", Revision: pinnedNoveltyRevision, Complete: true, Content: "package recovery\nfunc existingMarker() {}\n"}},
			Commits: []ideationRepositoryCommit{{Revision: pinnedNoveltyRevision, Change: "change recovery behavior"}},
		},
	}
}

func semanticCandidate(snapshot discoverySnapshot, projectID string) model.Direction {
	return model.Direction{ProjectID: projectID, Category: "harden", Title: "Improve recovery", Description: "Recover work reliably.", Problem: "Older recovery failure", Mechanism: "Restore an interrupted operation", Components: []string{"internal/recovery"}, Evidence: snapshot.Evidence, ExpectedBenefit: "Reduce lost work", EffortEstimate: "Small", ProblemKind: "opportunity", Uncertainty: []string{"Measure recovery rates"}, ImplementationState: "not_established", ImplementationExplanation: "The captured current recovery source contains no interrupted-operation restore mechanism.", ImplementationCitations: []model.ImplementationCitation{{Kind: "code", Ref: "internal/recovery.go", Revision: pinnedNoveltyRevision, StartLine: 1, EndLine: 2, Quote: "package recovery\nfunc existingMarker() {}"}}}
}
