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
	task.Issue.Title, task.Issue.Body = "Indexing regression", ""
	task.PlanVersion = 4
	task.Handoff = model.Handoff{CompletedCriteria: []string{"Verified fixture integrity ✓"}}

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
		{"over-count", "Use the indexing sample"},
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
	// Seed persisted history without generating filesystem run logs for each old attempt.
	historyStore := &store.Store{DB: engine.Store.DB}
	var smallPrompt, smallKey, smallTightKey string
	for _, span := range [][2]int{{0, 10}, {10, 1000}} {
		changes := make([]store.Change, 0, 2*(span[1]-span[0]))
		for n := span[0]; n < span[1]; n++ {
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
		prompt, key, decisions, minimum := replay(t, allowance)
		want := []memoryRecallDecision{
			{"selected", recallIncluded}, {"second", recallIncluded}, {"third", recallIncluded},
			{"over-count", "lesson_limit"}, {"unmatched", recallUnmatched},
		}
		if !strings.Contains(prompt, lesson) || strings.Count(prompt, `"note":`) != maxRecallLessons ||
			!slices.Equal(decisions, want) {
			t.Fatalf("history %d: incomplete lesson or incorrect recall evidence: %+v", span[1], decisions)
		}
		tight, tightKey, decisions, _ := replay(t, minimum)
		for i := range maxRecallLessons {
			want[i].Reason = recallContextBudget
		}
		if len(tight) != minimum || strings.Contains(tight, `"note":`) || !slices.Equal(decisions, want) {
			t.Fatalf("history %d: advisory was not omitted whole with reasons: %+v", span[1], decisions)
		}
		if span[0] == 0 {
			smallPrompt, smallKey, smallTightKey = prompt, key, tightKey
		} else if prompt != smallPrompt || key != smallKey || tightKey != smallTightKey {
			t.Fatal("growing out-of-scope history changed the replayed pack or stored evidence key")
		}
	}
}
