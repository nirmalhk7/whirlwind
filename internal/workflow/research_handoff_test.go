package workflow

import (
	"strings"
	"testing"

	"whirlwind/internal/github"
	"whirlwind/internal/model"
	"whirlwind/internal/provider"
)

func TestRepairResumeHasOneHandoffAndRejectsStaleCheckpoint(t *testing.T) {
	e, task, cwd := testEngine(t)
	ctx := t.Context()
	head, err := github.Run(ctx, cwd, "git", "rev-parse", "HEAD")
	requireWorkflowSuccess(t, err)
	task.Stage, task.Base, task.ReviewedCommit = "repair", "", head
	task.Plan = &model.PlanSpecification{Specification: "Keep the verified requirement."}
	const replay = "Keep exact row ordering when timestamps match."
	task.Handoff.CompletedCriteria = []string{replay}
	step := taskStep{Engine: e, ctx: ctx, task: task}
	base, err := step.reviewRepairPrompt("", "")
	requireWorkflowSuccess(t, err)
	run := agentRun{Engine: e, ctx: ctx, task: task, input: provider.Input{Role: "code", CWD: cwd, Prompt: base}}
	run.prepareHandoff()
	if strings.Count(run.input.Prompt, replay) != 1 || !strings.Contains(run.input.Prompt, "Repair checkpoint: current HEAD is the reviewed candidate "+head) {
		t.Fatalf("repair lost or repeated its checkpoint: %s", run.input.Prompt)
	}
	run.task.ReviewedCommit = strings.Repeat("a", 40)
	run.input.Prompt = base
	run.prepareHandoff()
	if strings.Contains(run.input.Prompt, "Repair checkpoint:") || strings.Count(run.input.Prompt, replay) != 1 {
		t.Fatalf("stale checkpoint did not fall back to the complete handoff: %s", run.input.Prompt)
	}
}

func TestProjectMemoryPrefersSpecificAndNonduplicatedLessons(t *testing.T) {
	notes := []model.RoleLesson{
		{AttemptID: "generic", Note: "ordering ordering ordering ordering"},
		{AttemptID: "exact", Note: "Preserve timestamp ordering"},
		{AttemptID: "duplicate", Note: "Preserve timestamp ordering"},
		{AttemptID: "unrelated", Note: "Check typography scale"},
	}
	got, err := renderProjectMemory(notes, "Review timestamp ordering")
	requireWorkflowSuccess(t, err)
	want := []memoryRecallDecision{
		{AttemptID: "exact", Reason: recallIncluded},
		{AttemptID: "duplicate", Reason: "duplicate_note"},
		{AttemptID: "generic", Reason: recallIncluded},
		{AttemptID: "unrelated", Reason: recallUnmatched},
	}
	for i, decision := range want {
		if len(got.Decisions) != len(want) || got.Decisions[i] != decision {
			t.Fatalf("unexpected recall decisions: %#v", got.Decisions)
		}
	}
	if strings.Count(got.Prompt, "Preserve timestamp ordering") != 1 || len(got.Prompt) > maxMemoryPromptBytes {
		t.Fatalf("memory duplication or budget exceeded: %s", got.Prompt)
	}
}
