package workflow

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	ctxengine "whirlwind/internal/context"
	"whirlwind/internal/model"
	"whirlwind/internal/policy"
	"whirlwind/internal/provider"
	"whirlwind/internal/store"
)

func TestProjectMemoryIsBoundedAndScopedInAgentInput(t *testing.T) {
	ctx := t.Context()
	engine, task, _ := testEngine(t)
	project, err := engine.Project(ctx, task.ProjectID)
	requireWorkflowSuccess(t, err)
	view, err := engine.ReadProjectMemory(ctx, project.ID, "code")
	requireWorkflowSuccess(t, err)
	if view.Enabled || len(view.Lessons) != 0 {
		t.Fatal("legacy project unexpectedly has memory")
	}
	project = setTestMemoryPolicy(t, engine, project, true)
	other := project
	other.ID = "separate-memory-project"
	other = setTestMemoryPolicy(t, engine, other, true)

	remember := func(p model.Project, role string, n int, note string, version int) (int, string) {
		t.Helper()
		id := fmt.Sprintf("%s-%s-memory-%02d", p.ID, role, n)
		source := model.Attempt{AttemptID: id, Role: role, ProjectID: p.ID, PlanVersion: task.PlanVersion,
			Finished: true, FinishedAt: "2026-01-02T00:00:00Z", PolicyHash: "source-policy", ContextCommit: "source-commit"}
		if p.ID == task.ProjectID {
			source.Task = task.ID
		} else {
			source.OperationID = id
		}
		requireWorkflowSuccess(t, engine.Store.Put(ctx, "sessions", id, source, 0))
		current, err := engine.RememberProjectLesson(ctx, p.ID, role, id, note, p.PolicyHash, version)
		requireWorkflowSuccess(t, err)
		return current, id
	}
	version := 0
	var source string
	for n := range maxRoleLessons + 2 {
		note := fmt.Sprintf("unrelated observation %02d", n)
		if n >= 4 && n <= 8 {
			note = fmt.Sprintf("indexing tip %02d", n)
		}
		if n == 3 {
			note = "Fix the indexing regression by using the repository fixture. api_key=synthetic-test-token"
		}
		version, source = remember(project, "code", n, note, version)
	}
	_, otherSource := remember(other, "code", 1, "indexing regression other project", 0)
	remember(project, "review", 1, "indexing regression Reviewer only", 0)

	requireMemoryWriteBoundaries(t, engine, project, source, otherSource, version)
	run := requireMemoryPromptScope(t, engine, project, task)
	requireMemoryOptOut(t, run, source, version)
}

const (
	memoryTestPrompt = "Current approved task"
	memoryTestIssue  = "Indexing regression"
)

func TestProposedProjectLessonRemainsQuarantined(t *testing.T) {
	ctx := t.Context()
	engine, task, _ := testEngine(t)
	project, err := engine.Project(ctx, task.ProjectID)
	requireWorkflowSuccess(t, err)
	project = setTestMemoryPolicy(t, engine, project, true)
	source := model.Attempt{AttemptID: "correction-source", ProjectID: project.ID, Role: "code",
		Task: task.ID, PlanVersion: 4, Finished: true, FinishedAt: "2026-01-02T00:00:00Z", PolicyHash: project.PolicyHash}
	persist := func(version int) {
		t.Helper()
		requireWorkflowSuccess(t, engine.Store.Put(ctx, "sessions", source.AttemptID, source, version))
	}
	propose := func(note string, version int) (int, error) {
		return engine.ProposeProjectLesson(ctx, project.ID, source.Role, source.AttemptID, note, project.PolicyHash, version)
	}
	task.Issue.Title = memoryTestIssue
	run := &agentRun{Engine: engine, ctx: ctx, project: project, task: task, input: provider.Input{Role: source.Role}}
	requireQuarantine := func() {
		t.Helper()
		recall, err := run.projectMemoryPrompt()
		requireWorkflowSuccess(t, err)
		if recall.Prompt != "" || len(recall.Decisions) != 0 {
			t.Fatalf("quarantined correction entered recall: %+v", recall)
		}
	}
	const note = "Keep the indexing sample small. api_key=synthetic-test-token"
	persist(0)
	if _, err := propose(note, 0); err == nil {
		t.Fatal("candidate without a source commit was accepted")
	}
	const sourceCommit = "1111111111111111111111111111111111111111"
	source.ContextCommit = sourceCommit
	persist(1)
	version, err := propose(note, 0)
	requireWorkflowSuccess(t, err)
	requireQuarantine()
	if repeated, err := propose("  "+note+"  ", version); err != nil || repeated != version {
		t.Fatalf("equivalent correction did not deduplicate: version=%d error=%v", repeated, err)
	}
	if _, err := propose("Keep the indexing sample large.", version); err == nil {
		t.Fatal("conflicting feedback overwrote the existing candidate")
	}
	source.ContextCommit = "2222222222222222222222222222222222222222"
	persist(2)
	if _, err := propose(note, version); err == nil {
		t.Fatal("existing candidate was rebound to a changed source revision")
	}
	if _, err := engine.ProposeProjectLesson(ctx, project.ID, "plan", source.AttemptID, note, project.PolicyHash, 0); !errors.Is(err, errInvalidMemorySource) {
		t.Fatalf("candidate crossed role boundary: %v", err)
	}
	other := project
	other.ID = "separate-correction-project"
	other = setTestMemoryPolicy(t, engine, other, true)
	if _, err := engine.ProposeProjectLesson(ctx, other.ID, source.Role, source.AttemptID, note, other.PolicyHash, 0); !errors.Is(err, errInvalidMemorySource) {
		t.Fatalf("candidate crossed project boundary: %v", err)
	}
	view, err := engine.ReadProjectMemory(ctx, project.ID, source.Role)
	requireWorkflowSuccess(t, err)
	if view.Version != 1 || len(view.Lessons) != 0 || len(view.Candidates) != 1 {
		t.Fatalf("unexpected inspected memory: %+v", view)
	}
	candidate := view.Candidates[0]
	if candidate.State != model.LessonQuarantined || candidate.Trigger != model.LessonCorrection ||
		candidate.Note != "Keep the indexing sample small. api_key=[redacted]" ||
		candidate.SourceCommit != sourceCommit || candidate.SourceAttemptVersion != 2 || candidate.AttemptID != source.AttemptID {
		t.Fatalf("unexpected candidate: %+v", candidate)
	}
	requireQuarantine()
}

func TestProjectMemoryCandidateLifecycle(t *testing.T) {
	ctx := t.Context()
	engine, task, _ := testEngine(t)
	project, err := engine.Project(ctx, task.ProjectID)
	requireWorkflowSuccess(t, err)
	project = setTestMemoryPolicy(t, engine, project, true)
	const role, attemptID, otherAttemptID = "code", "correction-attempt", "other-correction"
	const note = "Keep the indexing sample small."
	source := model.Attempt{AttemptID: attemptID, ProjectID: project.ID, Role: role, Task: task.ID, PlanVersion: 4,
		Finished: true, FinishedAt: "2026-01-02T00:00:00Z", PolicyHash: project.PolicyHash, ContextCommit: strings.Repeat("1", 40)}
	other := source
	other.AttemptID = otherAttemptID
	requireWorkflowSuccess(t, engine.Store.Put(ctx, "sessions", attemptID, source, 0))
	requireWorkflowSuccess(t, engine.Store.Put(ctx, "sessions", otherAttemptID, other, 0))
	version, err := engine.ProposeProjectLesson(ctx, project.ID, role, attemptID, note, project.PolicyHash, 0)
	requireWorkflowSuccess(t, err)
	version, err = engine.ProposeProjectLesson(ctx, project.ID, role, otherAttemptID, "Keep the indexing fixture readable.", project.PolicyHash, version)
	requireWorkflowSuccess(t, err)
	before, err := engine.ReadProjectMemory(ctx, project.ID, role)
	requireWorkflowSuccess(t, err)
	if before.Version != version || len(before.Candidates) != 2 || before.Candidates[1].AttemptID != attemptID {
		t.Fatalf("unexpected initial candidate snapshot: %+v", before)
	}
	setDisabled := func(version int, disabled bool) (int, error) {
		return engine.SetProjectLessonCandidateDisabled(ctx, project.ID, role, attemptID, version, disabled)
	}
	if _, err := setDisabled(version-1, true); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("disable accepted an older inspection: %v", err)
	}
	if _, err := setDisabled(version, false); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("rollback accepted a quarantined candidate: %v", err)
	}
	version, err = setDisabled(version, true)
	requireWorkflowSuccess(t, err)
	requireCandidateView := func(state string) {
		t.Helper()
		view, err := engine.ReadProjectMemory(ctx, project.ID, role)
		requireWorkflowSuccess(t, err)
		want := before.Candidates[1]
		want.State = state
		if view.Version != version || len(view.Lessons) != 0 || len(view.Candidates) != 2 ||
			view.Candidates[0] != before.Candidates[0] || view.Candidates[1] != want {
			t.Fatalf("unexpected candidate state or provenance: %+v", view)
		}
		task.Issue.Title = memoryTestIssue
		run := &agentRun{Engine: engine, ctx: ctx, project: project, task: task, input: provider.Input{Role: role}}
		recall, err := run.projectMemoryPrompt()
		requireWorkflowSuccess(t, err)
		if recall.Prompt != "" || len(recall.Decisions) != 0 {
			t.Fatalf("candidate in state %q entered recall: %+v", state, recall)
		}
	}
	if repeated, err := engine.ProposeProjectLesson(ctx, project.ID, role, attemptID, note, project.PolicyHash, version); err != nil || repeated != version {
		t.Fatalf("duplicate proposal changed disabled state: version=%d error=%v", repeated, err)
	}
	requireCandidateView(model.LessonDisabled)
	if _, err := setDisabled(version-1, false); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("rollback accepted an older inspection: %v", err)
	}
	version, err = setDisabled(version, false)
	requireWorkflowSuccess(t, err)
	requireCandidateView(model.LessonQuarantined)
	source.ContextCommit = strings.Repeat("2", 40)
	requireWorkflowSuccess(t, engine.Store.Put(ctx, "sessions", attemptID, source, 1))
	version, err = setDisabled(version, true)
	requireWorkflowSuccess(t, err)
	if _, err := setDisabled(version, false); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("rollback accepted a changed source: %v", err)
	}
	requireCandidateView(model.LessonDisabled)

	setTestMemoryPolicy(t, engine, project, false)
	if _, err := setDisabled(version, false); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("rollback accepted a disabled policy: %v", err)
	}
	setTestMemoryPolicy(t, engine, project, true)
	if _, err := setDisabled(version, false); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("rollback restored a prior approval's candidate: %v", err)
	}
}

func TestRenderProjectMemoryOmitsUnmatchedNotes(t *testing.T) {
	const unmatchedNote = "Use small typography samples"
	notes := []model.RoleLesson{{AttemptID: "unmatched-attempt", Note: unmatchedNote}}
	recall, err := renderProjectMemory(notes, memoryTestIssue)
	requireWorkflowSuccess(t, err)
	if recall.Prompt != "" {
		t.Fatalf("unmatched lesson appeared in advisory input: %s", recall.Prompt)
	}
	if len(recall.Decisions) != 1 || recall.Decisions[0].Reason != recallUnmatched {
		t.Fatalf("missing reason for unmatched note: %+v", recall.Decisions)
	}

	notes = append(notes, model.RoleLesson{AttemptID: "matching-attempt", Note: "Use the indexing fixture"})
	recall, err = renderProjectMemory(notes, memoryTestIssue)
	requireWorkflowSuccess(t, err)
	if !strings.Contains(recall.Prompt, "Use the indexing fixture") || strings.Contains(recall.Prompt, unmatchedNote) {
		t.Fatalf("mixed recall did not isolate the relevant lesson: %s", recall.Prompt)
	}
	if len(recall.Decisions) != 2 || recall.Decisions[0] != (memoryRecallDecision{AttemptID: "matching-attempt", Reason: recallIncluded}) {
		t.Fatalf("missing reason for included note: %+v", recall.Decisions)
	}
	recall.recordContextBudget(false)
	if recall.Decisions[0].Reason != recallContextBudget {
		t.Fatalf("note rejected by the context budget reported as included: %+v", recall.Decisions)
	}
}

func TestRenderProjectMemoryIncludesFiveCompleteLessonsWithinUTF8Budget(t *testing.T) {
	lessons := make([]model.RoleLesson, 7)
	for i := range lessons {
		lessons[i] = model.RoleLesson{
			AttemptID: fmt.Sprintf("indexing-attempt-%d", i), PlanID: "approved-plan",
			PlanVersion: 3, SourcePolicy: "approved-policy", SourceCommit: "source-commit",
			SourceAttemptEvidence: strings.Repeat("a", 64), SourcePlanEvidence: strings.Repeat("b", 64),
			SourceVerificationID: "verification-id", SourceVerificationEvidence: strings.Repeat("c", 64),
			Note: fmt.Sprintf("Use the indexing fixture 🧪 %d", i),
		}
	}
	recall, err := renderProjectMemory(lessons, memoryTestIssue)
	requireWorkflowSuccess(t, err)
	if got := strings.Count(recall.Prompt, `"attempt_id"`); got != 5 {
		t.Fatalf("recall included %d lessons, want five complete lessons: %s", got, recall.Prompt)
	}
	if size := len([]byte(recall.Prompt)); size > 2048 {
		t.Fatalf("recall exceeded its UTF-8 byte budget: %d", size)
	}
	if !strings.Contains(recall.Prompt, `"source_policy":"approved-policy"`) || !strings.Contains(recall.Prompt, `"source_commit":"source-commit"`) {
		t.Fatalf("included lessons lost their provenance: %s", recall.Prompt)
	}
	for _, private := range []string{"source_attempt_evidence", "source_plan_evidence", "source_verification_evidence", strings.Repeat("a", 64)} {
		if strings.Contains(recall.Prompt, private) {
			t.Fatalf("internal evidence digest entered the prompt: %s", private)
		}
	}
	if len(recall.Decisions) != 7 {
		t.Fatalf("missing decisions for whole omitted lessons: %+v", recall.Decisions)
	}
}

func TestProjectMemoryInvalidatesChangedEvidenceButIgnoresDelayedUsage(t *testing.T) {
	for _, mutation := range []memoryEvidenceMutation{
		{name: "attempt outcome", attemptStatus: "failed"},
		{name: "approved plan", planApprovedHash: "changed-approved-hash"},
		{name: "policy", policyAllowedPath: "changed.txt"},
		{name: "commit", reviewedCommit: "changed-reviewed-commit"},
		{name: "verification", runnerPassed: memoryBool(false)},
		{name: "verification results", runnerResults: []string{"changed indexing check result"}},
		{name: "verification manifest", runnerManifestCommit: "changed-source-commit"},
		{name: "legacy verification report", legacyPassed: memoryBool(false)},
		{name: "legacy verification results", legacyResults: []string{"changed legacy indexing result"}},
	} {
		t.Run(mutation.name, func(t *testing.T) {
			fixture := newMemoryEvidenceFixture(t)
			assertMemoryEvidenceRecall(t, fixture, true)
			mutateMemoryEvidence(t, fixture, mutation)
			assertMemoryEvidenceRecall(t, fixture, false)
		})
	}

	t.Run("delayed usage metadata", func(t *testing.T) {
		fixture := newMemoryEvidenceFixture(t)
		record, err := fixture.engine.Store.Get(fixture.ctx, "sessions", fixture.source.AttemptID)
		requireWorkflowSuccess(t, err)
		changed := fixture.source
		inputTokens, outputTokens := int64(900), int64(100)
		changed.Usage = &model.Usage{InputTokens: &inputTokens, OutputTokens: &outputTokens}
		requireWorkflowSuccess(t, fixture.engine.Store.Put(fixture.ctx, "sessions", fixture.source.AttemptID, changed, record.Version))
		assertMemoryEvidenceRecall(t, fixture, true)
	})
}

type memoryEvidenceMutation struct {
	name, attemptStatus, planApprovedHash, policyAllowedPath, reviewedCommit, runnerManifestCommit string
	runnerPassed, legacyPassed                                                                     *bool
	runnerResults, legacyResults                                                                   []string
}

type memoryEvidenceFixture struct {
	ctx     context.Context
	engine  *Engine
	project model.Project
	task    model.ExecutionPlan
	source  model.Attempt
}

const memoryVerificationPlanCommit = "source-commit"

func memoryBool(value bool) *bool { return &value }

func newMemoryEvidenceFixture(t *testing.T) *memoryEvidenceFixture {
	t.Helper()
	ctx := t.Context()
	engine, task, _ := testEngine(t)
	project, err := engine.Project(ctx, task.ProjectID)
	requireWorkflowSuccess(t, err)
	project = setTestMemoryPolicy(t, engine, project, true)
	taskRecord, err := engine.Store.Get(ctx, "execution_plans", task.ID)
	requireWorkflowSuccess(t, err)
	task.Approved = true
	task.Plan = &model.PlanSpecification{RepositoryTestInventory: "indexing tests"}
	task.PlanDocument = &model.PlanDocument{Path: "plans/approved.md", Hash: "document-hash", ApprovedHash: "approved-hash", PlanVersion: task.PlanVersion, PolicyHash: project.PolicyHash}
	task.VerificationID = "memory-verification"
	requireWorkflowSuccess(t, engine.Store.Put(ctx, "execution_plans", task.ID, task, taskRecord.Version))
	fixture := &memoryEvidenceFixture{ctx: ctx, engine: engine, project: project, task: task,
		source: model.Attempt{AttemptID: "evidence-attempt", ProjectID: project.ID, Role: "code", Task: task.ID,
			PlanVersion: task.PlanVersion, Finished: true, FinishedAt: "2026-01-02T00:00:00Z", Status: "complete",
			PolicyHash: project.PolicyHash, ContextCommit: memoryVerificationPlanCommit}}
	requireWorkflowSuccess(t, engine.Store.Put(ctx, "verification", task.VerificationID, fixture.verificationRecord(), 0))
	requireWorkflowSuccess(t, engine.Store.Put(ctx, "sessions", fixture.source.AttemptID, fixture.source, 0))
	_, err = engine.RememberProjectLesson(ctx, project.ID, fixture.source.Role, fixture.source.AttemptID, "Use the indexing fixture", project.PolicyHash, 0)
	requireWorkflowSuccess(t, err)
	return fixture
}

func (fixture *memoryEvidenceFixture) verificationRecord() map[string]any {
	provenance := model.Provenance{Task: fixture.task.ID, PlanVersion: fixture.task.PlanVersion, Head: memoryVerificationPlanCommit,
		Base: "base-commit", PolicyHash: fixture.project.PolicyHash, VerificationID: fixture.task.VerificationID}
	return map[string]any{"stage": "complete", "provenance": provenance,
		"runner_manifest": map[string]any{"candidate_commit": memoryVerificationPlanCommit},
		"runner_report":   map[string]any{"passed": true, "results": []string{"indexing check passed"}},
		"report":          map[string]any{"passed": true, "results": []string{"legacy indexing check passed"}}}
}

func mutateMemoryEvidence(t *testing.T, fixture *memoryEvidenceFixture, mutation memoryEvidenceMutation) {
	t.Helper()
	if mutation.attemptStatus != "" {
		record, err := fixture.engine.Store.Get(fixture.ctx, "sessions", fixture.source.AttemptID)
		requireWorkflowSuccess(t, err)
		changed := fixture.source
		changed.Status = mutation.attemptStatus
		requireWorkflowSuccess(t, fixture.engine.Store.Put(fixture.ctx, "sessions", fixture.source.AttemptID, changed, record.Version))
	}
	if mutation.planApprovedHash != "" || mutation.reviewedCommit != "" {
		record, err := fixture.engine.Store.Get(fixture.ctx, "execution_plans", fixture.task.ID)
		requireWorkflowSuccess(t, err)
		changed := fixture.task
		if mutation.planApprovedHash != "" {
			changed.PlanDocument.ApprovedHash = mutation.planApprovedHash
		}
		if mutation.reviewedCommit != "" {
			changed.ReviewedCommit = mutation.reviewedCommit
		}
		requireWorkflowSuccess(t, fixture.engine.Store.Put(fixture.ctx, "execution_plans", fixture.task.ID, changed, record.Version))
	}
	if mutation.policyAllowedPath != "" {
		content := "project_memory: true\nallowed_paths: [" + mutation.policyAllowedPath + "]\nrisk_rules: [{level: low, paths: ['**']}]\nchecks: [{name: regression, command: [true-check]}]\n"
		rules, hash, err := policy.ParseManagedPolicy(fixture.project.ID, content)
		requireWorkflowSuccess(t, err)
		policyRecord, err := fixture.engine.Store.Get(fixture.ctx, policy.ManagedPolicyResource, fixture.project.ID)
		requireWorkflowSuccess(t, err)
		requireWorkflowSuccess(t, fixture.engine.Store.Put(fixture.ctx, policy.ManagedPolicyResource, fixture.project.ID, model.ProjectPolicyDocument{ProjectID: fixture.project.ID, Content: content}, policyRecord.Version))
		projectRecord, err := fixture.engine.Store.Get(fixture.ctx, "projects", fixture.project.ID)
		requireWorkflowSuccess(t, err)
		fixture.project.ManagedPolicy, fixture.project.Policy, fixture.project.PolicyHash = true, rules, hash
		requireWorkflowSuccess(t, fixture.engine.Store.Put(fixture.ctx, "projects", fixture.project.ID, fixture.project, projectRecord.Version))
	}
	if mutation.runnerPassed != nil || mutation.runnerResults != nil || mutation.runnerManifestCommit != "" || mutation.legacyPassed != nil || mutation.legacyResults != nil {
		record, err := fixture.engine.Store.Get(fixture.ctx, "verification", fixture.task.VerificationID)
		requireWorkflowSuccess(t, err)
		updated := fixture.verificationRecord()
		if mutation.runnerPassed != nil || mutation.runnerResults != nil {
			updated["runner_report"] = map[string]any{"passed": true, "results": []string{"indexing check passed"}}
			report := updated["runner_report"].(map[string]any)
			if mutation.runnerPassed != nil {
				report["passed"] = *mutation.runnerPassed
			}
			if mutation.runnerResults != nil {
				report["results"] = mutation.runnerResults
			}
		}
		if mutation.runnerManifestCommit != "" {
			updated["runner_manifest"] = map[string]any{"candidate_commit": mutation.runnerManifestCommit}
		}
		if mutation.legacyPassed != nil || mutation.legacyResults != nil {
			updated["report"] = map[string]any{"passed": true, "results": []string{"legacy indexing check passed"}}
			report := updated["report"].(map[string]any)
			if mutation.legacyPassed != nil {
				report["passed"] = *mutation.legacyPassed
			}
			if mutation.legacyResults != nil {
				report["results"] = mutation.legacyResults
			}
		}
		requireWorkflowSuccess(t, fixture.engine.Store.Put(fixture.ctx, "verification", fixture.task.VerificationID, updated, record.Version))
	}
}

func assertMemoryEvidenceRecall(t *testing.T, fixture *memoryEvidenceFixture, want bool) {
	t.Helper()
	task := fixture.task
	task.Issue.Title = memoryTestIssue
	run := &agentRun{Engine: fixture.engine, ctx: fixture.ctx, project: fixture.project, task: task, input: provider.Input{Role: fixture.source.Role}}
	recall, err := run.projectMemoryPrompt()
	requireWorkflowSuccess(t, err)
	included := strings.Contains(recall.Prompt, "Use the indexing fixture")
	if included != want {
		t.Fatalf("lesson included=%t, want %t: %+v", included, want, recall)
	}
}

func TestIdeationMemoryUsesRepositoryEvidenceInContextPack(t *testing.T) {
	ctx := t.Context()
	engine, task, repo := testEngine(t)
	project, err := engine.Project(ctx, task.ProjectID)
	requireWorkflowSuccess(t, err)
	project = setTestMemoryPolicy(t, engine, project, true)
	other := project
	other.ID = "separate-ideation-project"
	other = setTestMemoryPolicy(t, engine, other, true)

	const (
		relevant  = "inventory-lesson"
		unrelated = "typography-lesson"
		note      = "Use inventory query fixtures"
	)
	remember := func(p model.Project, role, source, lesson string, version int) int {
		t.Helper()
		attempt := model.Attempt{AttemptID: source, ProjectID: p.ID, Role: role, OperationID: source,
			Finished: true, FinishedAt: "2026-01-02T00:00:00Z", PolicyHash: p.PolicyHash}
		requireWorkflowSuccess(t, engine.Store.Put(ctx, "sessions", source, attempt, 0))
		next, err := engine.RememberProjectLesson(ctx, p.ID, role, source, lesson, p.PolicyHash, version)
		requireWorkflowSuccess(t, err)
		return next
	}
	version := remember(project, "ideate", relevant, note, 0)
	remember(project, "ideate", unrelated, "Typography innovation", version)
	remember(project, "review", "review-lesson", note, 0)
	remember(other, "ideate", "other-project-lesson", note, 0)

	writeDiscoveryFile(t, repo, "src/storage.go", "package storage\n// The inventory query returns available stock.\n")
	prompt, previous, snapshot, unchanged, err := engine.prepareDiscovery(ctx, project)
	requireWorkflowSuccess(t, err)
	if unchanged || !strings.Contains(prompt, "inventory query") {
		t.Fatal("fixture source missing from the generation prompt")
	}
	// Stop after context assembly, before any adapter is invoked.
	putFixtureAgent(t, engine.Store, "ideate", model.AgentConfig{Role: "ideate"})
	request := newDirectionGenerationRequest(ctx, project, prompt, previous, snapshot)
	request.scratch = t.TempDir()
	if _, _, _, err := engine.generateDirectionAttempt(ctx, request, nil); err == nil || !strings.Contains(err.Error(), "no configured agent queue") {
		t.Fatalf("generation did not reach the route boundary: %v", err)
	}

	records, err := engine.Store.List(ctx, "context_packs")
	requireWorkflowSuccess(t, err)
	if len(records) != 1 {
		t.Fatalf("expected one generation context pack, got %d", len(records))
	}
	evidence, err := store.Decode[struct {
		Pack   ctxengine.ContextPack  `json:"pack"`
		Recall []memoryRecallDecision `json:"memory_recall"`
	}](records[0])
	requireWorkflowSuccess(t, err)
	if evidence.Pack.Role != "ideate" || len(evidence.Recall) != 2 ||
		evidence.Recall[0] != (memoryRecallDecision{AttemptID: relevant, Reason: recallIncluded}) ||
		evidence.Recall[1] != (memoryRecallDecision{AttemptID: unrelated, Reason: recallUnmatched}) {
		t.Fatalf("unexpected ideation memory evidence: %+v", evidence)
	}
}

func TestMemoryRecallEvidenceDistinguishesOmissionsForTheSamePrompt(t *testing.T) {
	engine, task, _ := testEngine(t)
	run := &agentRun{Engine: engine, ctx: t.Context(), task: task}
	const (
		key          = "same-prompt"
		kind         = "context_packs"
		firstSource  = "source-one"
		secondSource = "source-two"
	)
	pack := ctxengine.ContextPack{ID: key, Prompt: "private advisory text"}
	for _, source := range []string{firstSource, secondSource, firstSource} {
		requireWorkflowSuccess(t, run.saveContextPack(key, pack, []memoryRecallDecision{{AttemptID: source, Reason: recallUnmatched}}))
	}
	records, err := engine.Store.List(run.ctx, kind)
	requireWorkflowSuccess(t, err)
	if len(records) != 2 {
		t.Fatalf("same prompt did not preserve distinct recall evidence: %d records", len(records))
	}
	seen := map[string]bool{}
	for _, record := range records {
		evidence, err := store.Decode[struct {
			Recall []memoryRecallDecision `json:"memory_recall"`
		}](record)
		requireWorkflowSuccess(t, err)
		if len(evidence.Recall) != 1 || evidence.Recall[0].Reason != recallUnmatched || strings.Contains(string(record.Data), pack.Prompt) {
			t.Fatal("recall evidence omitted reasons or persisted prompt prose")
		}
		seen[evidence.Recall[0].AttemptID] = true
	}
	if !seen[firstSource] || !seen[secondSource] {
		t.Fatalf("recall omitted source identities: %+v", seen)
	}
}

func requireMemoryWriteBoundaries(t *testing.T, engine *Engine, project model.Project, source, otherSource string, version int) {
	t.Helper()
	ctx := t.Context()
	if _, err := engine.RememberProjectLesson(ctx, project.ID, "code", source, strings.Repeat("a", maxLessonBytes+1), project.PolicyHash, version); err == nil {
		t.Fatal("oversize note was accepted")
	}
	if _, err := engine.RememberProjectLesson(ctx, project.ID, "code", otherSource, "foreign source", project.PolicyHash, version); err == nil {
		t.Fatal("source from a different project was accepted")
	}
	if _, err := engine.RememberProjectLesson(ctx, project.ID, "plan", source, "different role", project.PolicyHash, 0); err == nil {
		t.Fatal("source from a different role was accepted")
	}
	got, err := engine.ReadProjectMemory(ctx, project.ID, "code")
	requireWorkflowSuccess(t, err)
	if len(got.Lessons) != maxRoleLessons || got.Version != version || got.Lessons[len(got.Lessons)-1].Note != "unrelated observation 02" {
		t.Fatalf("memory did not evict the oldest notes: %+v", got)
	}
	if _, err := engine.ClearProjectMemory(ctx, project.ID, "code", version-1); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("stale clear: %v", err)
	}
	if _, err := engine.RememberProjectLesson(ctx, project.ID, "code", source, got.Lessons[0].Note, project.PolicyHash, version-1); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("stale remember: %v", err)
	}
	if repeated, err := engine.RememberProjectLesson(ctx, project.ID, "code", source, got.Lessons[0].Note, project.PolicyHash, version); repeated != version || err != nil {
		t.Fatalf("duplicate note advanced memory: version=%d, error=%v", repeated, err)
	}
}

func requireMemoryPromptScope(t *testing.T, engine *Engine, project model.Project, task model.ExecutionPlan) *agentRun {
	t.Helper()
	ctx := t.Context()

	task.Issue.Title, task.Issue.Body = memoryTestIssue, ""
	run := &agentRun{Engine: engine, ctx: ctx, project: project, task: task, input: provider.Input{Role: "code", Prompt: memoryTestPrompt}}
	requireWorkflowSuccess(t, run.buildContextPack())
	prompt := run.input.Prompt
	for _, expected := range []string{memoryTestPrompt, "Fix the indexing regression", "source-policy", "source-commit", "api_key=[redacted]"} {
		if !strings.Contains(prompt, expected) {
			t.Fatalf("missing %q in prompt: %s", expected, prompt)
		}
	}
	for _, forbidden := range []string{"synthetic-test-token", "other project", "Reviewer only", "unrelated observation 11"} {
		if strings.Contains(prompt, forbidden) {
			t.Fatalf("unexpected recall of %q in prompt: %s", forbidden, prompt)
		}
	}
	if strings.Count(prompt, `"note":`) != 5 || !strings.HasPrefix(prompt, memoryTestPrompt) {
		t.Fatalf("incorrect bounded advisory input: %s", prompt)
	}
	mandatory := memoryTestPrompt
	pack, err := (ctxengine.Index{}).Pack(ctxengine.PackRequest{Required: mandatory, MaxInputTokens: 256, Advisory: strings.Repeat("x", 512)})
	requireWorkflowSuccess(t, err)
	if !strings.HasPrefix(pack.Prompt, mandatory) || strings.Contains(pack.Prompt, "xxxxx") || pack.AdvisoryIncluded {
		t.Fatal("advisory took priority over required prompt")
	}

	return run
}

func requireMemoryOptOut(t *testing.T, run *agentRun, source string, version int) {
	t.Helper()
	ctx, engine, project := t.Context(), run.Engine, run.project

	var copied int
	requireWorkflowSuccess(t, engine.Store.DB.QueryRowContext(ctx, "SELECT count(*) FROM events WHERE instr(data,?) > 0", "Fix the indexing regression").Scan(&copied))
	if copied != 0 {
		t.Fatal("memory contents copied into generic events")
	}
	setTestMemoryPolicy(t, engine, project, false)
	if recall, err := run.projectMemoryPrompt(); recall.Prompt != "" || len(recall.Decisions) != 0 || err != nil {
		t.Fatalf("stale enabled project retained recall: %+v %v", recall, err)
	}
	if _, err := engine.RememberProjectLesson(ctx, project.ID, "code", source, "replay prior policy", project.PolicyHash, version); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("write survived opt-out: %v", err)
	}
	reapproved := setTestMemoryPolicy(t, engine, project, true)
	got, err := engine.ReadProjectMemory(ctx, reapproved.ID, "code")
	requireWorkflowSuccess(t, err)
	if !got.Enabled || len(got.Lessons) != 0 {
		t.Fatalf("earlier approval's notes returned on same-content re-approval: %+v", got)
	}
	setTestMemoryPolicy(t, engine, project, false)
	_, err = engine.ClearProjectMemory(ctx, project.ID, "code", version)
	requireWorkflowSuccess(t, err)
	remembered := setTestMemoryPolicy(t, engine, project, true)
	got, err = engine.ReadProjectMemory(ctx, remembered.ID, "code")
	requireWorkflowSuccess(t, err)
	if !got.Enabled || len(got.Lessons) != 0 {
		t.Fatalf("cleared notes returned after re-approval: %+v", got)
	}
}

func setTestMemoryPolicy(t *testing.T, engine *Engine, project model.Project, enable bool) model.Project {
	t.Helper()
	ctx := t.Context()
	content := fmt.Sprintf("project_memory: %t\nallowed_paths: [result.txt]\nrisk_rules: [{level: low, paths: ['**']}]\nchecks: [{name: regression, command: [true-check]}]\n", enable)
	p, hash, err := policy.ParseManagedPolicy(project.ID, content)
	requireWorkflowSuccess(t, err)
	project.ManagedPolicy, project.Policy, project.PolicyHash = true, p, hash
	save := func(kind string, value any) {
		t.Helper()
		r, err := engine.Store.Get(ctx, kind, project.ID)
		if !errors.Is(err, store.ErrNotFound) {
			requireWorkflowSuccess(t, err)
		}
		requireWorkflowSuccess(t, engine.Store.Put(ctx, kind, project.ID, value, r.Version))
	}
	save(policy.ManagedPolicyResource, model.ProjectPolicyDocument{ProjectID: project.ID, Content: content})
	save("projects", project)
	return project
}

func TestProjectMemoryRecallRevalidatesAttemptProvenance(t *testing.T) {
	ctx := t.Context()
	engine, task, _ := testEngine(t)
	project, err := engine.Project(ctx, task.ProjectID)
	requireWorkflowSuccess(t, err)
	project = setTestMemoryPolicy(t, engine, project, true)

	const note = "Use the indexing fixture"
	source := model.Attempt{
		AttemptID: "indexing-attempt", ProjectID: project.ID, Role: "code",
		Task: task.ID, PlanVersion: task.PlanVersion, PolicyHash: project.PolicyHash, ContextCommit: "fixture-source-revision",
		Finished: true, FinishedAt: "2026-01-02T00:00:00Z",
	}
	requireWorkflowSuccess(t, engine.Store.Put(ctx, "sessions", source.AttemptID, source, 0))
	version, err := engine.RememberProjectLesson(ctx, project.ID, source.Role, source.AttemptID, note, project.PolicyHash, 0)
	requireWorkflowSuccess(t, err)
	if _, err := engine.RememberProjectLesson(ctx, project.ID, source.Role, source.AttemptID, "Check the indexing fixture", project.PolicyHash, version); err == nil {
		t.Fatal("conflicting duplicate replaced the original lesson")
	}

	task.Issue.Title = memoryTestIssue
	recall := func(t *testing.T) projectMemoryRecall {
		t.Helper()
		run := &agentRun{Engine: engine, ctx: ctx, project: project, task: task, input: provider.Input{Role: source.Role}}
		got, err := run.projectMemoryPrompt()
		requireWorkflowSuccess(t, err)
		return got
	}
	if got := recall(t); !strings.Contains(got.Prompt, note) {
		t.Fatalf("valid lesson was omitted: %+v", got)
	}

	requireInvalidSource := func(t *testing.T, got projectMemoryRecall) {
		t.Helper()
		if got.Prompt != "" || len(got.Decisions) != 1 ||
			got.Decisions[0] != (memoryRecallDecision{AttemptID: source.AttemptID, Reason: recallInvalidSource}) {
			t.Fatalf("expected the lesson to be omitted for invalid provenance: %+v", got)
		}
	}

	for _, test := range []struct {
		name   string
		change func(*model.Attempt)
	}{
		{"source revision", func(a *model.Attempt) { a.ContextCommit = "replaced-revision" }},
		{"source policy", func(a *model.Attempt) { a.PolicyHash = "replaced-policy" }},
		{"plan version", func(a *model.Attempt) { a.PlanVersion++ }},
		{"project", func(a *model.Attempt) { a.ProjectID = "another-project" }},
		{"role", func(a *model.Attempt) { a.Role = "review" }},
		{"unfinished", func(a *model.Attempt) { a.Finished = false }},
	} {
		t.Run(test.name, func(t *testing.T) {
			record, err := engine.Store.Get(ctx, "sessions", source.AttemptID)
			requireWorkflowSuccess(t, err)
			changed := source
			test.change(&changed)
			requireWorkflowSuccess(t, engine.Store.Put(ctx, "sessions", source.AttemptID, changed, record.Version))
			requireInvalidSource(t, recall(t))
		})
	}
	_, err = engine.Store.DB.ExecContext(ctx, "DELETE FROM resources WHERE kind='sessions' AND id=?", source.AttemptID)
	requireWorkflowSuccess(t, err)
	requireInvalidSource(t, recall(t))
	view, err := engine.ReadProjectMemory(ctx, project.ID, source.Role)
	requireWorkflowSuccess(t, err)
	if len(view.Lessons) != 1 || view.Lessons[0].Note != note {
		t.Fatalf("operator could not inspect the original lesson: %+v", view)
	}
}
