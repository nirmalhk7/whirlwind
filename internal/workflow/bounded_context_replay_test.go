package workflow

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	ctxengine "whirlwind/internal/context"
	"whirlwind/internal/model"
	"whirlwind/internal/provider"
	"whirlwind/internal/store"
)

func TestBoundedContextReplayWithGrowingHistory(t *testing.T) {
	engine, task, _ := testEngine(t)
	ctx := t.Context()
	project, err := engine.Project(ctx, task.ProjectID)
	requireWorkflowSuccess(t, err)
	project = setTestMemoryPolicy(t, engine, project, true)
	taskRecord, err := engine.Store.Get(ctx, "execution_plans", task.ID)
	requireWorkflowSuccess(t, err)
	task.Issue.Title, task.Issue.Body = "Indexing regression", ""
	task.PlanVersion = 4
	task.Handoff = model.Handoff{CompletedCriteria: []string{"Verified fixture integrity ✓"}}
	requireWorkflowSuccess(t, engine.Store.Put(ctx, "execution_plans", task.ID, task, taskRecord.Version))

	const (
		required    = "Policy: edit only result.txt. Approved acceptance: retain the full résumé fixture."
		lesson      = "Keep the indexing fixture intact: 界🧪"
		quarantined = "Use the indexing correction quarantine-marker"
		history     = "raw-history-marker"
	)
	chosen := model.Provider{ID: "fake", Kind: "acp"}
	source := model.Attempt{
		ProjectID: project.ID, Task: task.ID, PlanVersion: task.PlanVersion, Role: "code",
		CWD: project.Path, Provider: chosen.ID, Transport: chosen.Kind,
		Finished: true, FinishedAt: "2026-01-02T00:00:00Z",
		PolicyHash: project.PolicyHash, ContextCommit: strings.Repeat("a", 40),
	}
	version := 0
	for _, evidence := range []struct{ id, note string }{
		{"unmatched", "Preserve the report format"},
		{"third", "Keep the indexing input"},
		{"second", "Use the indexing harness"},
		{"selected", lesson},
	} {
		source.AttemptID = evidence.id
		requireWorkflowSuccess(t, engine.Store.Put(ctx, "sessions", evidence.id, source, 0))
		version, err = engine.RememberProjectLesson(ctx, project.ID, source.Role, evidence.id, evidence.note, project.PolicyHash, version)
		requireWorkflowSuccess(t, err)
	}
	source.AttemptID, source.SessionID = "resume-source", "retained-session"
	requireWorkflowSuccess(t, engine.Store.Put(ctx, "sessions", source.AttemptID, source, 0))
	_, err = engine.ProposeProjectLesson(ctx, project.ID, source.Role, source.AttemptID, quarantined, project.PolicyHash, version)
	requireWorkflowSuccess(t, err)

	questions := model.QuestionSet{
		ID: "clarification", TaskID: task.ID, PlanVersion: task.PlanVersion, Status: "answered",
		Questions: []model.Question{{ID: "q", Text: "Which label?"}},
		Answers:   map[string]string{"q": "Use café"},
	}
	requireWorkflowSuccess(t, engine.Store.Put(ctx, "questions", questions.ID, questions, 0))

	replay := func(t *testing.T, limit int) (string, string, []memoryRecallDecision, int) {
		t.Helper()
		run := &agentRun{Engine: engine, ctx: ctx, project: project, task: task,
			input: provider.Input{Role: source.Role, CWD: project.Path, Prompt: required, OperationID: "fixture-operation"}}
		run.prepareHandoff()
		requireWorkflowSuccess(t, run.answeredQuestions())
		mandatory := run.input.Prompt
		minimum, err := run.index.Pack(ctxengine.PackRequest{
			Required: mandatory, Role: run.input.Role, PolicyHash: project.PolicyHash,
		})
		requireWorkflowSuccess(t, err)
		memoryRecall, err := run.projectMemoryPrompt()
		requireWorkflowSuccess(t, err)
		if len(memoryRecall.Prompt) > 2048 {
			t.Fatalf("memory block exceeded its independent UTF-8 byte cap: %d", len(memoryRecall.Prompt))
		}
		run.project.Policy.ContextInputTokens = limit
		requireWorkflowSuccess(t, run.buildContextPack())
		requireWorkflowSuccess(t, run.prepareAttemptResume(chosen))
		if run.resumeSource != source.AttemptID || run.input.SessionID != source.SessionID {
			t.Fatalf("history changed resume selection: %q, %q", run.resumeSource, run.input.SessionID)
		}
		prompt := run.input.Prompt
		if len(prompt) > limit || !utf8.ValidString(prompt) || strings.ContainsRune(prompt, utf8.RuneError) ||
			!strings.HasPrefix(prompt, mandatory) ||
			!strings.Contains(prompt, "Verified fixture integrity ✓") || !strings.Contains(prompt, "Use café") ||
			strings.Contains(prompt, history) || strings.Contains(prompt, quarantined) {
			t.Fatalf("replay violated the input contract at %d bytes: %q", limit, prompt)
		}
		record, err := engine.Store.Get(ctx, "context_packs", run.contextPackKey)
		requireWorkflowSuccess(t, err)
		evidence, err := store.Decode[struct {
			Pack   ctxengine.ContextPack  `json:"pack"`
			Recall []memoryRecallDecision `json:"memory_recall"`
		}](record)
		requireWorkflowSuccess(t, err)
		if evidence.Pack.EstimatedTokens != len(prompt) {
			t.Fatalf("stored budget estimate = %d, prompt bytes = %d", evidence.Pack.EstimatedTokens, len(prompt))
		}
		return prompt, run.contextPackKey, evidence.Recall, minimum.EstimatedTokens
	}

	const allowance = 2048
	const widerAllowance = 4096
	// Seed persisted history without generating filesystem run logs for each old attempt.
	historyStore := &store.Store{DB: engine.Store.DB}
	seedHistory := func(start, end int) {
		t.Helper()
		changes := make([]store.Change, 0, 2*(end-start))
		for n := start; n < end; n++ {
			id := fmt.Sprintf("old-%04d", n)
			old := source
			old.AttemptID, old.PlanVersion, old.Error = id, task.PlanVersion-1, history
			oldQuestions := questions
			oldQuestions.ID, oldQuestions.AttemptID, oldQuestions.PlanVersion = id, id, old.PlanVersion
			oldQuestions.Answers = map[string]string{"q": history}
			changes = append(changes, store.Change{Kind: "sessions", ID: id, Value: old},
				store.Change{Kind: "questions", ID: id, Value: oldQuestions})
		}
		requireWorkflowSuccess(t, historyStore.Write(ctx, changes, nil))
	}

	seedHistory(0, 10)
	smallPrompt, smallKey, smallDecisions, minimum := replay(t, allowance)
	wantSmall := []memoryRecallDecision{
		{"selected", recallIncluded}, {"second", recallIncluded}, {"third", recallIncluded},
		{"unmatched", recallUnmatched},
	}
	if !strings.Contains(smallPrompt, lesson) || strings.Count(smallPrompt, `"note":`) != 3 ||
		!slices.Equal(smallDecisions, wantSmall) {
		t.Fatalf("2,048-byte total allowance did not preserve applicable lessons: %+v", smallDecisions)
	}
	tight, smallTightKey, decisions, _ := replay(t, minimum)
	wantSmallTight := slices.Clone(wantSmall)
	for i := range wantSmallTight {
		if wantSmallTight[i].Reason == recallIncluded {
			wantSmallTight[i].Reason = recallContextBudget
		}
	}
	if len(tight) != minimum || strings.Contains(tight, `"note":`) || !slices.Equal(decisions, wantSmallTight) {
		t.Fatalf("minimum total allowance did not omit advisory lessons whole: %+v", decisions)
	}
	seedHistory(10, 1000)
	historyPrompt, historyKey, historyDecisions, historyMinimum := replay(t, allowance)
	if historyPrompt != smallPrompt || historyKey != smallKey || !slices.Equal(historyDecisions, wantSmall) || historyMinimum != minimum {
		t.Fatal("growing out-of-scope history changed the 2,048-byte replayed pack or stored evidence key")
	}
	historyTight, historyTightKey, historyTightDecisions, _ := replay(t, historyMinimum)
	if historyTight != tight || historyTightKey != smallTightKey || !slices.Equal(historyTightDecisions, wantSmallTight) {
		t.Fatal("growing out-of-scope history changed the minimum-budget replay or stored evidence key")
	}

	// Grow applicability beyond the five-lesson recall cap. The independent
	// 2,048-byte memory block remains bounded while a larger total context leaves room.
	memory, err := engine.ReadProjectMemory(ctx, project.ID, source.Role)
	requireWorkflowSuccess(t, err)
	version = memory.Version
	for _, evidence := range []struct{ id, note string }{
		{"over-count", "Use the indexing sample"},
		{"fourth", "Use the indexing examples"},
		{"fifth", "Keep the indexing controls"},
	} {
		extra := source
		extra.AttemptID, extra.Task, extra.PlanVersion, extra.OperationID = evidence.id, "", 0, evidence.id
		requireWorkflowSuccess(t, engine.Store.Put(ctx, "sessions", evidence.id, extra, 0))
		version, err = engine.RememberProjectLesson(ctx, project.ID, source.Role, evidence.id, evidence.note, project.PolicyHash, version)
		requireWorkflowSuccess(t, err)
	}
	widePrompt, _, wideDecisions, _ := replay(t, widerAllowance)
	wantWide := []memoryRecallDecision{
		{"fifth", recallIncluded}, {"fourth", recallIncluded}, {"over-count", recallIncluded},
		{"selected", recallIncluded}, {"second", recallIncluded}, {"third", "lesson_limit"}, {"unmatched", recallUnmatched},
	}
	if !strings.Contains(widePrompt, lesson) || strings.Count(widePrompt, `"note":`) != 5 ||
		!slices.Equal(wideDecisions, wantWide) || len(widePrompt) > widerAllowance {
		t.Fatalf("larger allowance did not fit five complete lessons: %+v", wideDecisions)
	}
}
