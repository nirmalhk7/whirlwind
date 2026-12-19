package workflow

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"whirlwind/internal/model"
	"whirlwind/internal/provider"
	"whirlwind/internal/store"
)

type concurrentStageStart struct {
	cwd, runtime, sandbox, attempt, requestedSession string
}

func TestSameProjectAgentAttemptsOverlapWithIndependentSessions(t *testing.T) {
	for _, role := range []string{"plan", "code", "review", "finalizer"} {
		t.Run(role, func(t *testing.T) {
			testSameProjectAgentAttemptsOverlap(t, role, false)
		})
	}
}

func TestCancellingOneOverlappingAttemptDoesNotCancelItsPeer(t *testing.T) {
	testSameProjectAgentAttemptsOverlap(t, "plan", true)
}

func testSameProjectAgentAttemptsOverlap(t *testing.T, role string, cancelOne bool) {
	t.Helper()
	e, template, _ := testEngine(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	settingsRecord, err := e.Store.Get(ctx, "settings", "global")
	requireWorkflowSuccess(t, err)
	settings := e.settings(ctx)
	settings.Admission.Pools = nil
	requireWorkflowSuccess(t, e.Store.Put(ctx, "settings", "global", settings, settingsRecord.Version))
	project, err := e.Project(ctx, template.ProjectID)
	requireWorkflowSuccess(t, err)
	tasks := []model.ExecutionPlan{
		approveConcurrentPlan(t, e, project, template, "plan-a", "unit", concurrentPlanAFile),
		approveConcurrentPlan(t, e, project, template, "plan-b", "unit", concurrentPlanBFile),
	}
	inputs := make([]provider.Input, 0, len(tasks))
	for i := range tasks {
		inputs = append(inputs, concurrentStageInput(t, ctx, e, project, &tasks[i], role))
	}

	started := make(chan concurrentStageStart, len(tasks))
	release := make(chan struct{})
	e.Adapter = func(model.Provider) provider.Adapter {
		return connectionAdapterFunc(func(ctx context.Context, input provider.Input, hooks provider.Hooks) (provider.Output, error) {
			if input.Execution == nil || input.Role != role || input.ReadOnly != (role != "code") {
				return provider.Output{}, fmt.Errorf("unexpected execution profile for %s", input.Role)
			}
			profile := input.Execution
			started <- concurrentStageStart{input.CWD, profile.RuntimeDir, profile.SandboxName, profile.ExecutionID, input.SessionID}
			select {
			case <-release:
			case <-ctx.Done():
				return provider.Output{}, ctx.Err()
			}
			out := provider.Output{Text: "candidate inspected"}
			var err error
			if role != "finalizer" {
				out, err = (fakeAgent{score: 9}).Run(ctx, input, hooks)
			}
			out.SessionID = "session-" + profile.ExecutionID
			return out, err
		})
	}

	done := make(chan error, len(tasks))
	var workers sync.WaitGroup
	firstCtx, cancelFirst := context.WithCancel(ctx)
	defer cancelFirst()
	for i, task := range tasks {
		workers.Go(func() {
			attemptCtx := ctx
			if i == 0 {
				attemptCtx = firstCtx
			}
			_, err := e.agent(attemptCtx, project, task, inputs[i])
			done <- err
		})
	}
	defer func() { cancel(); workers.Wait() }()
	starts := make([]concurrentStageStart, 0, len(tasks))
	for range tasks {
		select {
		case start := <-started:
			starts = append(starts, start)
		case err := <-done:
			t.Fatalf("attempt exited before both %s agents were active: %v", role, err)
		case <-ctx.Done():
			t.Fatalf("both %s agents did not start concurrently: %v", role, ctx.Err())
		}
	}
	assertConcurrentStageStarts(t, starts, inputs)
	if cancelOne {
		cancelFirst()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("cancelled attempt returned %v", err)
			}
		case <-ctx.Done():
			t.Fatal("cancelled attempt did not exit")
		}
		close(release)
		requireWorkflowSuccess(t, <-done)
		return
	}
	close(release)
	for range tasks {
		requireWorkflowSuccess(t, <-done)
	}
	taskByWorktree := map[string]string{}
	for i, input := range inputs {
		cwd, err := filepath.EvalSymlinks(input.CWD)
		requireWorkflowSuccess(t, err)
		taskByWorktree[cwd] = tasks[i].ID
	}
	for _, start := range starts {
		record, err := e.Store.Get(ctx, "sessions", start.attempt)
		requireWorkflowSuccess(t, err)
		attempt, err := store.Decode[model.Attempt](record)
		requireWorkflowSuccess(t, err)
		if attempt.Task != taskByWorktree[start.cwd] || attempt.Role != role || attempt.SessionID != "session-"+start.attempt || attempt.RequestedSessionID != "" || attempt.RuntimeDirectory != start.runtime || attempt.SandboxName != start.sandbox {
			t.Fatalf("unexpected persisted session or sandbox identity for %s: %+v", role, attempt)
		}
	}
}

func concurrentStageInput(t *testing.T, ctx context.Context, e *Engine, project model.Project, task *model.ExecutionPlan, role string) provider.Input {
	t.Helper()
	step := &taskStep{Engine: e, ctx: ctx, project: project, task: *task}
	input := provider.Input{Role: role, ReadOnly: role != "code", Prompt: "Run the fixture task"}
	if role == "plan" {
		cwd, err := step.planningWorktree()
		requireWorkflowSuccess(t, err)
		input.CWD = cwd
		return input
	}
	requireWorkflowSuccess(t, e.prepareWorkspace(ctx, project, task))
	input.CWD = task.Worktree
	head := submissionGit(t, task.Worktree, "rev-parse", "HEAD")
	switch role {
	case "review":
		step.task = *task
		cwd, err := step.reviewerWorktree(head, "primary")
		requireWorkflowSuccess(t, err)
		input.CWD, input.Purpose = cwd, "primary"
	case "finalizer":
		input.CWD = filepath.Join(filepath.Dir(task.Worktree), "delivery-"+deliveryKey(task.ID, task.PlanVersion))
		input.Purpose = "local_delivery_summary"
		requireWorkflowSuccess(t, prepareScopedDeliveryWorktree(ctx, &model.LocalDelivery{
			OriginalWorktree: task.Worktree, Worktree: input.CWD, ReviewedCommit: head,
		}))
	}
	return input
}

func assertConcurrentStageStarts(t *testing.T, starts []concurrentStageStart, inputs []provider.Input) {
	t.Helper()
	a, b := starts[0], starts[1]
	if a.cwd == b.cwd || a.runtime == "" || b.runtime == "" || a.runtime == b.runtime ||
		a.sandbox == "" || b.sandbox == "" || a.sandbox == b.sandbox || a.attempt == "" || b.attempt == "" || a.attempt == b.attempt ||
		a.requestedSession != "" || b.requestedSession != "" {
		t.Fatalf("concurrent attempts reused worktree, runtime, sandbox or session: %+v", starts)
	}
	for _, input := range inputs {
		want, err := filepath.EvalSymlinks(input.CWD)
		requireWorkflowSuccess(t, err)
		if a.cwd != want && b.cwd != want {
			t.Fatalf("did not run in assigned worktree %q: %+v", want, starts)
		}
	}
}
