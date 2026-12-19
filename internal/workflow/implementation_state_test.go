package workflow

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"whirlwind/internal/model"
	"whirlwind/internal/policy"
	"whirlwind/internal/store"
)

func TestGeneratedIdeaDecoderPreservesOptionalImplementationAssessment(t *testing.T) {
	text := `[{"direction":"expand","what":"Add bounded cache","why":"Repeated work is expensive.","where":"cache/cache.go","how_it_helps":"Reuse recent results.","implementation_state":"already_implemented","implementation_explanation":"The existing code already bounds entries and evicts the least recently used item.","implementation_citations":[{"kind":"code","ref":"cache/cache.go","revision":"blob-current","start_line":2,"end_line":3,"quote":"func put(cache map[string]string, key, value string) {\n\tif len(cache) == 4 { delete(cache, oldest(cache)) }"},{"kind":"commit","ref":"commit-current"}]}]`
	directions, err := decodeGeneratedIdeas(text)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(directions[0])
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(encoded, &got); err != nil {
		t.Fatal(err)
	}
	if got["implementation_state"] != "already_implemented" || got["implementation_explanation"] != "The existing code already bounds entries and evicts the least recently used item." {
		t.Fatalf("decoder dropped implementation assessment: %s", encoded)
	}
	citations, ok := got["implementation_citations"].([]any)
	if !ok || len(citations) != 2 {
		t.Fatalf("decoder dropped implementation citations: %s", encoded)
	}
	codeCitation := citations[0].(map[string]any)
	if codeCitation["quote_hash"] == nil || codeCitation["quote"] != nil || strings.Contains(string(encoded), "func put(cache map") {
		t.Fatalf("decoder did not retain only a source-quote digest: %s", encoded)
	}
	snapshot := discoverySnapshot{Commit: "commit-current", implementationContext: ideationRepositoryContext{
		Sources: []ideationRepositorySource{{Path: "cache/cache.go", Revision: "blob-current", Complete: true, Content: "package cache\nfunc put(cache map[string]string, key, value string) {\n\tif len(cache) == 4 { delete(cache, oldest(cache)) }\n}"}},
		Commits: []ideationRepositoryCommit{{Revision: "commit-current"}},
	}}
	if _, reason := implementationAssessmentRejection(directions[0], snapshot); reason != "repository already implements the proposed behavior and mechanism" {
		t.Fatalf("decoded exact quote did not validate against captured source: %q", reason)
	}
	var restored model.Direction
	if err := json.Unmarshal(encoded, &restored); err != nil {
		t.Fatal(err)
	}
	if restored.ImplementationCitations[0].Quote != "" || restored.ImplementationCitations[0].QuoteHash == "" {
		t.Fatalf("durable citation did not keep only the digest: %+v", restored.ImplementationCitations[0])
	}
	if _, reason := implementationAssessmentRejection(restored, snapshot); reason != "repository already implements the proposed behavior and mechanism" {
		t.Fatalf("reloaded quote digest did not validate against pinned source: %q", reason)
	}
}

func TestGeneratedIdeaDecoderKeepsLegacyAssessmentUnknown(t *testing.T) {
	directions, err := decodeGeneratedIdeas(`[{"direction":"expand","what":"Add cache","why":"Repeated work is expensive.","where":"cache/cache.go","how_it_helps":"Reuse results."}]`)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(directions[0])
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(encoded, &got); err != nil {
		t.Fatal(err)
	}
	if _, exists := got["implementation_state"]; exists {
		t.Fatalf("legacy response acquired an implementation assessment: %s", encoded)
	}
}

func TestMissingCitationQuoteKeepsBatchAndRequiresRepair(t *testing.T) {
	directions, err := decodeGeneratedIdeas(`[{"direction":"expand","what":"Add cache","why":"Repeated work is expensive.","where":"cache/cache.go","how_it_helps":"Reuse results.","components":["cache.go"],"implementation_state":"not_established","implementation_explanation":"Current cache source does not implement this behavior.","implementation_citations":[{"kind":"code","ref":"cache.go","revision":"abc","start_line":1,"end_line":1}]},{"direction":"optimize","what":"Reuse cache","why":"Repeated work is expensive.","where":"cache/cache.go","how_it_helps":"Reuse results.","components":["cache.go"],"implementation_state":"not_established","implementation_explanation":"Current cache source does not implement this behavior.","implementation_citations":[{"kind":"code","ref":"cache.go","revision":"abc","start_line":1,"end_line":1,"quote":"func cacheGet() {}"}]}]`)
	if err != nil || len(directions) != 2 {
		t.Fatalf("one missing citation quote invalidated the complete batch: directions=%v err=%v", directions, err)
	}
	snapshot := discoverySnapshot{Files: map[string]string{"cache.go": "hash"}, implementationContext: ideationRepositoryContext{IndexedPathsComplete: true, IndexedPaths: []string{"cache.go"}, Sources: []ideationRepositorySource{{Path: "cache.go", Revision: "abc", Content: "func cacheGet() {}\n", Complete: true}}}}
	if _, reason := implementationAssessmentRejection(directions[0], snapshot); reason != implementationAssessmentNeedsRepairReason {
		t.Fatalf("candidate with missing quote did not request a bounded repair: %q", reason)
	}
	if _, reason := implementationAssessmentRejection(directions[1], snapshot); reason != "" {
		t.Fatalf("valid candidate in the same batch was blocked: %q", reason)
	}
}

func TestImplementationAssessmentRejectsIncompleteOrUntrustedEvidence(t *testing.T) {
	content := "package cache\nfunc put() {}\n"
	base := model.Direction{
		ImplementationState: "already_implemented", ImplementationExplanation: "Current code already implements the same behavior and mechanism.",
		ImplementationCitations: []model.ImplementationCitation{{Kind: "code", Ref: "cache/cache.go", Revision: "current-blob", StartLine: 1, EndLine: 2, Quote: "package cache\nfunc put() {}"}},
	}
	baseSnapshot := discoverySnapshot{Commit: "pinned-commit", implementationContext: ideationRepositoryContext{
		Sources: []ideationRepositorySource{{Path: "cache/cache.go", Revision: "current-blob", Complete: true, Content: content}},
		Commits: []ideationRepositoryCommit{{Revision: "pinned-commit", Change: "change cache behavior"}},
	}}
	cases := []struct {
		name      string
		candidate model.Direction
		snapshot  discoverySnapshot
	}{
		{name: "missing state", candidate: model.Direction{}},
		{name: "uncertain state", candidate: model.Direction{ImplementationState: "uncertain", ImplementationExplanation: "The current implementation is unclear.", ImplementationCitations: base.ImplementationCitations}, snapshot: baseSnapshot},
		{name: "partial file", candidate: base, snapshot: discoverySnapshot{implementationContext: ideationRepositoryContext{Sources: []ideationRepositorySource{{Path: "cache/cache.go", Revision: "current-blob", Complete: false, Content: content}}}}},
		{name: "documentation", candidate: model.Direction{ImplementationState: "already_implemented", ImplementationExplanation: base.ImplementationExplanation, ImplementationCitations: []model.ImplementationCitation{{Kind: "code", Ref: "README.md", Revision: "current-blob", StartLine: 1, EndLine: 2, Quote: "package cache\nfunc put() {}"}}}, snapshot: baseSnapshot},
		{name: "test file alone", candidate: model.Direction{ImplementationState: "already_implemented", ImplementationExplanation: base.ImplementationExplanation, ImplementationCitations: []model.ImplementationCitation{{Kind: "code", Ref: "cache/cache_test.go", Revision: "current-blob", StartLine: 1, EndLine: 2, Quote: "package cache\nfunc put() {}"}}}, snapshot: baseSnapshot},
		{name: "unsupported path", candidate: model.Direction{ImplementationState: "already_implemented", ImplementationExplanation: base.ImplementationExplanation, ImplementationCitations: []model.ImplementationCitation{{Kind: "code", Ref: "elsewhere/cache.go", Revision: "current-blob", StartLine: 1, EndLine: 2, Quote: "package cache\nfunc put() {}"}}}, snapshot: baseSnapshot},
		{name: "wrong revision", candidate: model.Direction{ImplementationState: "already_implemented", ImplementationExplanation: base.ImplementationExplanation, ImplementationCitations: []model.ImplementationCitation{{Kind: "code", Ref: "cache/cache.go", Revision: "old-blob", StartLine: 1, EndLine: 2, Quote: "package cache\nfunc put() {}"}}}, snapshot: baseSnapshot},
		{name: "wrong range", candidate: model.Direction{ImplementationState: "already_implemented", ImplementationExplanation: base.ImplementationExplanation, ImplementationCitations: []model.ImplementationCitation{{Kind: "code", Ref: "cache/cache.go", Revision: "current-blob", StartLine: 2, EndLine: 3, Quote: "package cache\nfunc put() {}"}}}, snapshot: baseSnapshot},
		{name: "wrong quote", candidate: model.Direction{ImplementationState: "already_implemented", ImplementationExplanation: base.ImplementationExplanation, ImplementationCitations: []model.ImplementationCitation{{Kind: "code", Ref: "cache/cache.go", Revision: "current-blob", StartLine: 1, EndLine: 2, Quote: "invented source"}}}, snapshot: baseSnapshot},
		{name: "commit only", candidate: model.Direction{ImplementationState: "already_implemented", ImplementationExplanation: base.ImplementationExplanation, ImplementationCitations: []model.ImplementationCitation{{Kind: "commit", Ref: "pinned-commit"}}}, snapshot: baseSnapshot},
		{name: "unreachable commit", candidate: model.Direction{ImplementationState: "already_implemented", ImplementationExplanation: base.ImplementationExplanation, ImplementationCitations: append(append([]model.ImplementationCitation{}, base.ImplementationCitations...), model.ImplementationCitation{Kind: "commit", Ref: "outside-history"})}, snapshot: baseSnapshot},
		{name: "other project snapshot", candidate: base, snapshot: discoverySnapshot{implementationContext: ideationRepositoryContext{Sources: []ideationRepositorySource{{Path: "different.go", Revision: "current-blob", Complete: true, Content: content}}}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			snapshot := tc.snapshot
			if len(snapshot.implementationContext.Sources) == 0 && tc.name != "other project snapshot" {
				snapshot = baseSnapshot
			}
			_, reason := implementationAssessmentRejection(tc.candidate, snapshot)
			if reason != implementationAssessmentNeedsRepairReason {
				t.Fatalf("unsupported implementation claim was not held for repair: %q", reason)
			}
		})
	}
}

func TestNotEstablishedRequiresMeaningfulCitationsForRelevantCompleteSources(t *testing.T) {
	content := "package cache\nfunc put() {}\n"
	candidate := model.Direction{
		ImplementationState: "not_established", ImplementationExplanation: "The current implementation does not have this behavior.",
		Components:              []string{"cache"},
		ImplementationCitations: []model.ImplementationCitation{{Kind: "code", Ref: "cache/cache.go", Revision: "current", StartLine: 2, EndLine: 2, Quote: "func put() {}"}},
	}
	snapshot := discoverySnapshot{Files: map[string]string{"cache/cache.go": "hash", "cache/other.go": "hash"}, implementationContext: ideationRepositoryContext{
		IndexedPathsComplete: true, SourceCoverageComplete: true,
		IndexedPaths: []string{"cache/cache.go", "cache/other.go"},
		Sources: []ideationRepositorySource{
			{Path: "cache/cache.go", Revision: "current", Complete: true, Content: content},
			{Path: "cache/other.go", Revision: "other", Complete: true, Content: "package cache\nfunc clear() {}\n"},
		},
	}}
	if _, reason := implementationAssessmentRejection(candidate, snapshot); reason != implementationAssessmentNeedsRepairReason {
		t.Fatalf("unrelated code citation accepted while relevant source was omitted: %q", reason)
	}

	candidate.Components = nil
	candidate.Evidence = []model.EvidenceRef{{Kind: "code", Ref: "cache/cache.go"}}
	candidate.ImplementationCitations[0] = model.ImplementationCitation{Kind: "code", Ref: "cache/cache.go", Revision: "current", StartLine: 1, EndLine: 1, Quote: "package cache"}
	if _, reason := implementationAssessmentRejection(candidate, snapshot); reason != implementationAssessmentNeedsRepairReason {
		t.Fatalf("package-only citation established absence: %q", reason)
	}

	candidate.ImplementationCitations[0] = model.ImplementationCitation{Kind: "code", Ref: "cache/cache.go", Revision: "current", StartLine: 2, EndLine: 2, Quote: "func put() {}"}
	if _, reason := implementationAssessmentRejection(candidate, snapshot); reason != "" {
		t.Fatalf("complete relevant source citation rejected: %q", reason)
	}
}

func TestDirectionAlreadyImplementedWithCurrentSourceIsRejectedAndRecordedWithoutQuote(t *testing.T) {
	e, _, repo := testEngine(t)
	ctx := context.Background()
	source := "package cache\nfunc put(cache map[string]string, key, value string) {\n\tif len(cache) == 4 { delete(cache, oldest(cache)) }\n}\n"
	if err := os.WriteFile(filepath.Join(repo, "cache.go"), []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	submissionGit(t, repo, "add", "cache.go")
	submissionGit(t, repo, "commit", "-m", "whirlwind-implementation-history-anchor")
	projectRecord, err := e.Store.Get(ctx, "projects", "p")
	if err != nil {
		t.Fatal(err)
	}
	project, err := store.Decode[model.Project](projectRecord)
	if err != nil {
		t.Fatal(err)
	}
	prompt, _, snapshot, _, err := e.prepareDiscovery(ctx, project)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(prompt, `"relevant_commits":[`) {
		changes, changeErr := policy.RelevantIdeationChanges(ctx, repo, snapshot.Commit, []string{"cache.go"}, ideationRepositoryHistoryLimit)
		t.Fatalf("ideation prompt omitted pinned relevant commit history: context=%s commit=%s changes=%+v err=%v", jsonText(snapshot.implementationContext), snapshot.Commit, changes, changeErr)
	}
	if strings.Contains(prompt, "whirlwind-implementation-history-anchor") {
		t.Fatal("ideation prompt included untrusted commit subject text")
	}
	if !strings.Contains(prompt, "implementation_state") || !strings.Contains(prompt, "implementation_citations") {
		t.Fatal("ideation prompt omitted the mandatory implementation assessment contract")
	}
	revision, exists := discoveryCodeEvidenceRevision(snapshot.Evidence, "cache.go")
	if !exists {
		t.Fatal("current source was not added to the captured evidence")
	}
	lines := strings.Split(source, "\n")
	candidate := model.Direction{
		ID: "already-built", ProjectID: project.ID, Category: "expand", Title: "Add bounded cache",
		Problem: "The cache can grow without a limit.", Mechanism: "Store entries in a bounded map and evict the least recently used item.",
		Components: []string{"cache"}, ExpectedBenefit: "Cap memory growth", EffortEstimate: "Small",
		ProblemKind: "opportunity", Uncertainty: []string{"Verify the intended cache bound"},
		Evidence:            []model.EvidenceRef{{Kind: "code", Ref: "cache.go"}},
		ImplementationState: "already_implemented", ImplementationExplanation: "Current source already enforces the same bound through the same eviction mechanism.",
		ImplementationCitations: []model.ImplementationCitation{
			{Kind: "code", Ref: "cache.go", Revision: revision, StartLine: 2, EndLine: 3, Quote: strings.Join(lines[1:3], "\n")},
			{Kind: "commit", Ref: snapshot.Commit},
		},
	}
	accepted, err := e.filterDirectionCandidates(ctx, directionGenerationRequest{project: project, snapshot: snapshot}, []model.Direction{candidate}, newCandidateValidationState(nil))
	if err != nil {
		t.Fatal(err)
	}
	if len(accepted) != 0 {
		t.Fatalf("candidate already implemented in captured current source was accepted: %+v", accepted)
	}
	history, err := e.Store.CompleteProposalHistory(ctx, project.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 1 || history[0].RejectionReason == "" {
		t.Fatalf("implementation rejection was not persisted: %+v", history)
	}
	encoded, err := json.Marshal(history[0])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), lines[1]) || strings.Contains(string(encoded), lines[2]) {
		t.Fatalf("rejection history leaked captured source text: %s", encoded)
	}
}
