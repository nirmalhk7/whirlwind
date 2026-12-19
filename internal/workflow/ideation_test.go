package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"whirlwind/internal/model"
	"whirlwind/internal/provider"
	"whirlwind/internal/store"
	"whirlwind/internal/testutil/openshell"
)

func ideaBatch(t *testing.T) []model.Direction {
	t.Helper()
	var ideas []model.Direction
	err := json.Unmarshal([]byte(`[
 {"category":"expand","title":"Slack integration","description":"Send task completion notifications to Slack."},
 {"category":"optimize","title":"Cache repository index","description":"Reuse unchanged file indexes to reduce scan latency."},
 {"category":"harden","title":"Recover expired leases","description":"Reconcile abandoned work after worker crashes."},
 {"category":"simplify","title":"Consolidate routing","description":"Replace duplicated route registration with one table."}
 ]`), &ideas)
	if err != nil {
		t.Fatal(err)
	}
	for n := range ideas {
		ideas[n].Evidence = []model.EvidenceRef{{Kind: "code", Ref: ".whirlwind.yaml"}}
		ideas[n].Problem = "Current " + ideas[n].Category + " problem in the repository"
		ideas[n].Mechanism = "Apply the " + ideas[n].Category + " change to resolve that problem"
		ideas[n].Components = []string{"internal/" + ideas[n].Category}
		ideas[n].RepositoryRevision = "current-revision"
		ideas[n].ExpectedBenefit = "Avoid repeated work"
		ideas[n].EffortEstimate = "Small scoped change"
		ideas[n].Uncertainty = []string{"Validate against representative workload"}
		ideas[n].ProblemKind = "opportunity"
	}
	return ideas
}

func TestValidateDirections(t *testing.T) {
	cases := []struct {
		name     string
		mutate   func([]model.Direction)
		previous []model.Direction
		invalid  bool
	}{
		{name: "four categories"},
		{name: "missing category", mutate: func(d []model.Direction) { d[0] = model.Direction{Title: d[0].Title, Description: d[0].Description} }, invalid: true},
		{name: "blank description", mutate: func(d []model.Direction) { d[0].Description = " \n\t" }, invalid: true},
		{name: "repeated description", mutate: func(d []model.Direction) { d[1].Description = d[0].Description }},
		{name: "normalized historical title", previous: []model.Direction{{Title: " SLACK--integration!! "}}},
		{name: "renamed historical description", previous: []model.Direction{{Title: "Different name", Description: "Send TASK completion notifications to Slack!"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			batch := ideaBatch(t)
			if tc.mutate != nil {
				tc.mutate(batch)
			}
			err := validateDirections(batch, tc.previous)
			if (err != nil) != tc.invalid {
				t.Fatalf("invalid=%v, error=%v", tc.invalid, err)
			}
		})
	}
	// Decode category variants through the same JSON boundary as provider output.
	for _, category := range []string{"unknown", ""} {
		batch := ideaBatch(t)
		raw, _ := json.Marshal(batch)
		raw = []byte(strings.Replace(string(raw), `"category":"optimize"`, `"category":"`+category+`"`, 1))
		_ = json.Unmarshal(raw, &batch)
		if err := validateDirections(batch, nil); err == nil {
			t.Fatalf("accepted duplicate/unknown category %q", category)
		}
	}
}

func TestValidateDirectionsRejectsTwoIdeasInOneCategory(t *testing.T) {
	batch := ideaBatch(t)
	batch[1].Category = "expand"
	if err := validateDirections(batch, nil); err == nil {
		t.Fatal("two candidates in one category were accepted")
	}
}

func TestIncompleteFourCategoryGenerationIsSavedButReturnsActionableError(t *testing.T) {
	prepared := prepareNoveltyTest(t, []string{`{"unique":true}`})
	prepared.fixture.batch = ideaBatch(t)[:2]
	err := prepared.engine.Ideate(context.Background(), prepared.project, "2026-10-30")
	if err == nil || !strings.Contains(err.Error(), "harden") || !strings.Contains(err.Error(), "simplify") {
		t.Fatalf("partial ideation did not report missing categories: %v", err)
	}
	rows, err := prepared.engine.Store.List(context.Background(), "directions")
	if err != nil || len(rows) != 4 { // two legacy fixture records plus two generated candidates
		t.Fatalf("partial proposals were not retained: count=%d error=%v", len(rows), err)
	}
	schedule, err := prepared.engine.Store.Get(context.Background(), "schedules", prepared.project.ID+":2026-10-30")
	if err != nil {
		t.Fatal(err)
	}
	var state struct {
		Stage   string   `json:"stage"`
		Missing []string `json:"missing_categories"`
	}
	if err := json.Unmarshal(schedule.Data, &state); err != nil {
		t.Fatal(err)
	}
	if state.Stage != "incomplete" || !strings.Contains(strings.Join(state.Missing, ","), "harden") {
		t.Fatalf("partial schedule is not recoverable: %+v", state)
	}
}

func TestGeneratedIdeasUseSupervisorAssignedIDs(t *testing.T) {
	directions, err := decodeGeneratedIdeas(`[{"id":"model-id","category":"expand","title":"Add native shares"}]`)
	requireWorkflowSuccess(t, err)
	request := directionGenerationRequest{project: model.Project{ID: "site"}}
	request.bindGeneratedDirections(directions)
	if len(directions) != 1 || !strings.HasPrefix(directions[0].ID, "idea_") {
		t.Fatalf("generated idea did not receive a supervisor ID: %+v", directions)
	}
}

func TestIdeationRepairsOnlyMissingCategoriesAndPreservesAcceptedCandidates(t *testing.T) {
	prepared := prepareNoveltyTest(t, []string{`{"unique":true}`, `{"unique":true}`})
	batch := ideaBatch(t)
	prepared.fixture.batches = [][]model.Direction{batch[:1], {batch[0], batch[1], batch[2], batch[3]}}
	if err := prepared.engine.Ideate(context.Background(), prepared.project, "2026-11-01"); err != nil {
		t.Fatalf("valid repaired four-category run failed: %v", err)
	}
	if prepared.fixture.generations != 2 {
		t.Fatalf("wanted initial and missing-category repair calls, got %d", prepared.fixture.generations)
	}
	rows, err := prepared.engine.Store.List(context.Background(), "directions")
	if err != nil || len(rows) != 6 {
		t.Fatalf("accepted candidates were lost or duplicated: count=%d err=%v", len(rows), err)
	}
	seen := map[string]int{}
	for _, row := range rows {
		direction, decodeErr := store.Decode[model.Direction](row)
		if decodeErr != nil {
			t.Fatal(decodeErr)
		}
		if direction.Day == "2026-11-01" {
			seen[direction.Category]++
		}
	}
	for _, category := range directionCategories {
		if seen[category] != 1 {
			t.Fatalf("category %s count=%d, want one: %v", category, seen[category], seen)
		}
	}
}

func TestIdeationRepairsUnresolvedImplementationAssessmentBeforePublishing(t *testing.T) {
	prepared := prepareNoveltyTest(t, nil)
	unresolved := ideaBatch(t)
	unresolved[0].ImplementationState = "fixture_missing"
	for n := range unresolved {
		if n > 0 {
			unresolved[n].ImplementationState = "uncertain"
			unresolved[n].ImplementationExplanation = "The available evidence does not settle whether this behavior exists."
			unresolved[n].ImplementationCitations = nil
		}
	}
	prepared.fixture.batches = [][]model.Direction{unresolved, ideaBatch(t)}
	if err := prepared.engine.Ideate(context.Background(), prepared.project, "2026-11-02"); err != nil {
		history, _ := prepared.engine.Store.CompleteProposalHistory(context.Background(), prepared.project.ID)
		t.Fatalf("valid bounded repair did not complete: %v; history=%+v; prompts=%v", err, history, prepared.fixture.generationPrompts)
	}
	if prepared.fixture.generations != 2 {
		t.Fatalf("unresolved implementation state did not trigger one repair call: %d", prepared.fixture.generations)
	}
	ideas, err := prepared.engine.Store.List(context.Background(), "ideas")
	if err != nil || len(ideas) != 4 {
		t.Fatalf("repair did not publish four inspected directions: ideas=%d err=%v", len(ideas), err)
	}
	history, err := prepared.engine.Store.CompleteProposalHistory(context.Background(), prepared.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	unresolvedHistory := 0
	for _, proposal := range history {
		if strings.Contains(proposal.RejectionReason, "implementation assessment is missing") {
			unresolvedHistory++
			if proposal.Fingerprint != "" {
				t.Fatalf("unresolved assessment poisoned the repair fingerprint: %+v", proposal)
			}
		}
	}
	if unresolvedHistory != 4 {
		t.Fatalf("unresolved attempts were not retained as retryable history: %d entries in %+v", unresolvedHistory, history)
	}
}

func TestIdeationPromptsWithDraftTitlesAndCompleteScopedHistory(t *testing.T) {
	f := prepareNoveltyTest(t, nil)
	ctx := t.Context()
	seedDraftIdeas(t, f.engine.Store, f.project.ID, 5)
	other := model.Project{ID: "other-project", Name: "Other", Path: t.TempDir()}
	requireWorkflowSuccess(t, f.engine.Store.Put(ctx, "projects", other.ID, other, 0))
	seedDraftIdeas(t, f.engine.Store, other.ID, 1)

	archivedID := f.project.ID + "-draft-3"
	approvedID := f.project.ID + "-draft-4"
	for _, id := range []string{archivedID, approvedID} {
		record, err := f.engine.Store.Get(ctx, "ideas", id)
		requireWorkflowSuccess(t, err)
		idea, err := store.Decode[model.Idea](record)
		requireWorkflowSuccess(t, err)
		if id == archivedID {
			idea.ArchivedAt = "2026-12-01T00:00:00Z"
		} else {
			idea.DecisionStatus = "approved"
		}
		requireWorkflowSuccess(t, f.engine.Store.Put(ctx, "ideas", id, idea, record.Version))
	}

	const rejected = "proposal-not-in-inbox"
	requireWorkflowSuccess(t, f.engine.Store.RecordProposalRejection(ctx, model.Proposal{
		ID: rejected, ProjectID: f.project.ID, Title: "Previously rejected idea", Fingerprint: "rejected-history-fixture",
	}, "Already covered"))
	var prompts []string
	f.engine.Adapter = func(model.Provider) provider.Adapter {
		return connectionAdapterFunc(func(ctx context.Context, in provider.Input, hooks provider.Hooks) (provider.Output, error) {
			input := in.Prompt
			files, err := filepath.Glob(filepath.Join(in.CWD, "ideation-input-*.md"))
			requireWorkflowSuccess(t, err)
			for _, file := range files {
				if strings.Contains(in.Prompt, filepath.Base(file)) {
					data, err := os.ReadFile(file)
					requireWorkflowSuccess(t, err)
					input = string(data)
					break
				}
			}
			historyFiles, err := filepath.Glob(filepath.Join(in.CWD, "whirlwind-history-*.json"))
			requireWorkflowSuccess(t, err)
			if len(historyFiles) != 1 || !strings.Contains(input, filepath.Base(historyFiles[0])) || !in.ReadOnly {
				t.Fatalf("history was not referenced by the read-only generator: files=%v", historyFiles)
			}
			history, err := os.ReadFile(historyFiles[0])
			requireWorkflowSuccess(t, err)
			for _, id := range []string{archivedID, approvedID, rejected} {
				if !strings.Contains(string(history), id) {
					t.Errorf("referenced history omitted %q", id)
				}
			}
			if strings.Contains(string(history), other.ID) || !strings.Contains(input, "Do not repeat semantically similar ideas") {
				t.Error("history crossed project scope or lacks the semantic novelty instruction")
			}
			prompts = append(prompts, input)
			return f.fixture.Run(ctx, in, hooks)
		})
	}
	f.fixture.batches = [][]model.Direction{f.fixture.batch[:1], f.fixture.batch[1:]}
	requireWorkflowSuccess(t, f.engine.Ideate(ctx, f.project, "2026-12-06"))
	if len(prompts) != 2 {
		t.Fatalf("expected generation and repair prompts, got %d", len(prompts))
	}
	for n, prompt := range prompts {
		_, section, ok := strings.Cut(prompt, "Current draft idea titles (project backlog):\n")
		if !ok {
			t.Errorf("attempt %d missing draft title section", n+1)
			continue
		}
		titlesJSON, _, _ := strings.Cut(section, "\n")
		var titles []string
		requireWorkflowSuccess(t, json.Unmarshal([]byte(titlesJSON), &titles))
		want := []string{f.project.ID + "-draft-0", f.project.ID + "-draft-1", f.project.ID + "-draft-2"}
		if !reflect.DeepEqual(titles, want) {
			t.Errorf("attempt %d draft titles = %q, want %q", n+1, titles, want)
		}
		if !strings.Contains(prompt, "Do not generate ideas similar to the current draft idea titles") {
			t.Errorf("attempt %d missing instruction to avoid similar drafts", n+1)
		}
		for _, title := range want {
			if strings.Contains(prompt, "Earlier issue "+title) || strings.Contains(prompt, "Existing draft "+title) {
				t.Errorf("attempt %d contains details for draft %q", n+1, title)
			}
		}
		if !strings.Contains(prompt, f.historical.Title) {
			t.Errorf("attempt %d missing prior non-draft history", n+1)
		}
	}
}

type ideationFixture struct {
	responses         []string
	t                 *testing.T
	batch             []model.Direction
	batches           [][]model.Direction
	generations       int
	calls             int
	generationPrompts []string
	worktrees         []string
	commits           []string
}

func (f *ideationFixture) Run(_ context.Context, in provider.Input, _ provider.Hooks) (provider.Output, error) {
	f.calls++
	f.worktrees = append(f.worktrees, in.CWD)
	commit, err := exec.Command("git", "-C", in.CWD, "rev-parse", "HEAD").Output()
	if err == nil {
		f.commits = append(f.commits, strings.TrimSpace(string(commit)))
	}
	f.generationPrompts = append(f.generationPrompts, in.Prompt)
	batch := f.batch
	if f.generations < len(f.batches) {
		batch = f.batches[f.generations]
	}
	batch = append([]model.Direction(nil), batch...)
	for n := range batch {
		if batch[n].ImplementationState == "fixture_missing" {
			batch[n].ImplementationState = ""
			batch[n].ImplementationExplanation = ""
			batch[n].ImplementationCitations = nil
		} else if batch[n].ImplementationState == "" {
			setFixtureImplementationAssessment(f.t, in.CWD, &batch[n])
		}
	}
	f.generations++
	if f.generations <= len(f.responses) {
		return provider.Output{Text: f.responses[f.generations-1], SessionID: "generator-session"}, nil
	}
	raw := fixtureGeneratedIdeasJSON(f.t, batch)
	return provider.Output{Text: string(raw), SessionID: "generator-session"}, nil
}

func setFixtureImplementationAssessment(t *testing.T, cwd string, candidate *model.Direction) {
	t.Helper()
	source, err := os.ReadFile(filepath.Join(cwd, "fixture.go"))
	if err != nil {
		t.Fatal(err)
	}
	quote := strings.TrimSuffix(string(source), "\n")
	revision := submissionGit(t, cwd, "rev-parse", "HEAD")
	candidate.ImplementationState = "not_established"
	candidate.Evidence = append(candidate.Evidence, model.EvidenceRef{Kind: "code", Ref: "fixture.go"})
	candidate.ImplementationExplanation = "The complete captured fixture source contains no proposed behavior or mechanism."
	candidate.ImplementationCitations = []model.ImplementationCitation{
		{Kind: "code", Ref: "fixture.go", Revision: revision, StartLine: 1, EndLine: 2, Quote: quote},
	}
}

func fixtureGeneratedIdeasJSON(t *testing.T, batch []model.Direction) []byte {
	t.Helper()
	if len(batch) == 0 {
		return []byte("[]")
	}
	raw, err := json.Marshal(batch)
	if err != nil {
		t.Fatal(err)
	}
	var rows []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatal(err)
	}
	for n, candidate := range batch {
		citations := make([]map[string]any, 0, len(candidate.ImplementationCitations))
		for _, citation := range candidate.ImplementationCitations {
			item := map[string]any{"kind": citation.Kind, "ref": citation.Ref}
			if citation.Kind == "code" {
				item["revision"], item["start_line"], item["end_line"], item["quote"] = citation.Revision, citation.StartLine, citation.EndLine, citation.Quote
			}
			citations = append(citations, item)
		}
		encoded, err := json.Marshal(citations)
		if err != nil {
			t.Fatal(err)
		}
		rows[n]["implementation_citations"] = encoded
	}
	raw, err = json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestGenerationUsesOnePinnedGitWorktreeWithoutNoveltyJudge(t *testing.T) {
	prepared := prepareNoveltyTest(t, []string{`{"unique":true}`})
	if err := prepared.engine.Ideate(context.Background(), prepared.project, "2026-10-31"); err != nil {
		t.Fatal(err)
	}
	if len(prepared.fixture.worktrees) != 1 || len(prepared.fixture.commits) != 1 || prepared.fixture.generations != 1 {
		t.Fatalf("expected one generation worktree call, paths=%v commits=%v generations=%d", prepared.fixture.worktrees, prepared.fixture.commits, prepared.fixture.generations)
	}
	for _, path := range prepared.fixture.worktrees {
		if filepath.Clean(path) == filepath.Clean(prepared.project.Path) {
			t.Fatalf("agent used the primary checkout: %q", path)
		}
	}
}

func TestIdeationLaterRunSkipsRepeatsAndKeepsDistinctDraft(t *testing.T) {
	f := prepareNoveltyTest(t, nil)
	ctx := context.Background()
	requireWorkflowSuccess(t, f.engine.Ideate(ctx, f.project, "2026-10-12"))
	batch := ideaBatch(t)
	batch[0].Title = "Renamed earlier idea"
	batch[0].Problem = strings.ToUpper(batch[0].Problem) + "!"
	batch[1].Problem = "Library catalog scans reread unchanged book records"
	batch[1].Mechanism = "Cache book records by the last catalog update"
	batch[1].Components = []string{"internal/catalog"}
	f.fixture.batch = batch

	// A new committed revision makes discovery run again. It does not change
	// the exact idea fingerprints or bypass the project history.
	if output, err := exec.Command("git", "-C", f.project.Path, "commit", "--allow-empty", "-m", "Refresh catalog fixture").CombinedOutput(); err != nil {
		t.Fatalf("commit fixture: %s: %v", output, err)
	}
	err := f.engine.Ideate(ctx, f.project, "2026-10-13")
	if !errors.Is(err, errIncompleteIdeation) {
		t.Fatalf("mixed batch should retain a partial result: %v", err)
	}
	ctx = context.WithValue(ctx, freshDiscoveryKey{}, true)
	if err := f.engine.Ideate(ctx, f.project, "2026-10-14"); !errors.Is(err, errIncompleteIdeation) {
		t.Fatalf("all-repeat batch should retain an empty result: %v", err)
	}
	ideas, err := f.engine.Store.List(ctx, "ideas")
	requireWorkflowSuccess(t, err)
	if len(ideas) != 5 {
		t.Fatalf("want four original drafts and one distinct draft, got %d", len(ideas))
	}
	var retainedDistinct bool
	for _, record := range ideas {
		idea, err := store.Decode[model.Idea](record)
		requireWorkflowSuccess(t, err)
		retainedDistinct = retainedDistinct || idea.Why == batch[1].Problem
		if idea.Title == batch[0].Title || idea.DecisionStatus != "draft" || idea.NoveltyMethod != model.IdeaExactFingerprintMethod || idea.NoveltyOutcome != "distinct" {
			t.Fatalf("incorrect exact comparison or draft state: %+v", idea)
		}
	}
	if !retainedDistinct {
		t.Fatal("later run lost the distinct catalog idea")
	}
	var rejected int
	err = f.engine.Store.DB.QueryRow("SELECT count(*) FROM idea_candidates WHERE status='rejected' AND reason LIKE 'exact fingerprint%'").Scan(&rejected)
	if err != nil || rejected == 0 {
		t.Fatalf("missing durable duplicate rejection: %d, %v", rejected, err)
	}
}

func TestUnchangedIdeationRunsAgainWithoutPostingRepeatIdeas(t *testing.T) {
	f := prepareNoveltyTest(t, nil)
	ctx := t.Context()
	requireWorkflowSuccess(t, f.engine.Ideate(ctx, f.project, "2026-10-12"))
	// Use the snapshot after the original ideas have entered project history.
	_, _, snapshot, _, err := f.engine.prepareDiscovery(WithFreshDiscovery(ctx, true), f.project)
	requireWorkflowSuccess(t, err)
	requireWorkflowSuccess(t, f.engine.saveDiscoverySnapshot(ctx, f.project.ID, snapshot))
	before, err := f.engine.Store.List(ctx, "inbox")
	requireWorkflowSuccess(t, err)
	calls := f.fixture.generations

	if err := f.engine.Ideate(ctx, f.project, "2026-10-13"); !errors.Is(err, errIncompleteIdeation) {
		t.Fatalf("repeat-only batch should produce no new ideas: %v", err)
	}
	if f.fixture.generations <= calls {
		t.Error("unchanged snapshot skipped the Ideation agent")
	}
	ideas, err := f.engine.Store.List(ctx, "ideas")
	requireWorkflowSuccess(t, err)
	if len(ideas) != 4 {
		t.Errorf("repeat-only batch added drafts: got %d ideas, want the original four", len(ideas))
	}
	after, err := f.engine.Store.List(ctx, "inbox")
	requireWorkflowSuccess(t, err)
	if !reflect.DeepEqual(before, after) {
		t.Errorf("repeat-only batch changed Inbox: got %d records, previously %d", len(after), len(before))
	}
}

type noveltyTestFixture struct {
	engine            *Engine
	project           model.Project
	fixture           *ideationFixture
	historical, other model.Direction
}

func prepareNoveltyTest(t *testing.T, reviews []string) noveltyTestFixture {
	t.Helper()
	openshell.Install(t)
	e, task, _ := testEngine(t)
	ctx := context.Background()
	record, _ := e.Store.Get(ctx, "providers", "fake")
	p, _ := store.Decode[model.Provider](record)
	p.Capabilities = append(p.Capabilities, "ideate")
	if err := e.Store.Put(ctx, "providers", "fake", p, record.Version); err != nil {
		t.Fatal(err)
	}
	putFixtureAgent(t, e.Store, "ideate", model.AgentConfig{Role: "ideate", Chain: []model.AgentChoice{{Provider: "fake", Model: "fixture"}}})
	historical := model.Direction{ID: "old", ProjectID: task.ProjectID, Title: "Webhook completion alerts", Description: "Notify Slack when a task finishes."}
	if err := e.Store.Put(ctx, "directions", historical.ID, historical, 0); err != nil {
		t.Fatal(err)
	}
	other := model.Direction{ID: "other", ProjectID: "other-project", Title: "Other project only"}
	if err := e.Store.Put(ctx, "directions", other.ID, other, 0); err != nil {
		t.Fatal(err)
	}
	_ = reviews // Retained as a fixture signature for tests sharing older setup helpers.
	fixture := &ideationFixture{t: t, batch: ideaBatch(t)}
	e.Adapter = func(model.Provider) provider.Adapter { return fixture }
	project, err := e.Project(ctx, task.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project.Path, "fixture.go"), []byte("package fixture\nfunc existingMarker() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	submissionGit(t, project.Path, "add", "fixture.go")
	submissionGit(t, project.Path, "commit", "-m", "Add current source fixture")
	return noveltyTestFixture{engine: e, project: project, fixture: fixture, historical: historical, other: other}
}
