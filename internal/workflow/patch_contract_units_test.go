package workflow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"whirlwind/internal/model"
	"whirlwind/internal/provider"
	"whirlwind/internal/store"
)

func TestPatchContractSchedulerAttributesUnitChanges(t *testing.T) {
	for _, test := range []struct {
		name  string
		files map[string][]string
		want  string
	}{
		{"distinct units", map[string][]string{"a": {"a.md"}, "b": {"b.md"}}, ""},
		{"legitimate no-op", map[string][]string{"a": {"a.md"}}, ""},
		{"sibling path with no-op sibling", map[string][]string{"a": {"a.md", "b.md"}}, "unit a: patch contract prohibits path \"b.md\""},
	} {
		t.Run(test.name, func(t *testing.T) {
			testPatchContractScheduler(t, test.files, test.want)
		})
	}
}

func testPatchContractScheduler(t *testing.T, files map[string][]string, want string) {
	t.Helper()
	ctx := t.Context()
	check := model.Check{Name: "fixture-result", Command: []string{"sh", "-c", "test -s a.md"}}
	e, draft := pendingCodingPairFixture(t, check)
	project, err := e.Project(ctx, draft.ProjectID)
	requireWorkflowSuccess(t, err)
	units := []model.Unit{
		{ID: "a", Objective: "Create a.md", AllowedPaths: []string{"a.md"}},
		{ID: "b", Objective: "Create b.md", Dependencies: []string{"a"}, AllowedPaths: []string{"b.md"}},
	}
	plan := *draft.Plan
	plan.Where = []string{"a.md", "b.md"}
	plan.Units = units
	plan.PatchContract = &model.PatchContract{Checks: []model.PatchRequirementCheck{{Requirement: "REQ-RESULT", Check: check.Name}}}
	_, version := localStoredTask(t, e, draft.ID)
	requireWorkflowSuccess(t, e.SaveLocalPlan(ctx, draft.ID, version, draft.PlanDocument.Hash, RenderPlanDocument(plan)))
	draft, _ = localStoredTask(t, e, draft.ID)
	task := approveCodingPair(t, e, draft)
	prepareLegacyWorkspaceFixture(t, e, project, &task)
	var calls []string
	e.Adapter = func(model.Provider) provider.Adapter {
		return connectionAdapterFunc(func(_ context.Context, in provider.Input, _ provider.Hooks) (provider.Output, error) {
			calls = append(calls, in.UnitID)
			for _, file := range files[in.UnitID] {
				if err := os.WriteFile(filepath.Join(in.CWD, file), []byte("fixture\n"), 0600); err != nil {
					return provider.Output{}, err
				}
			}
			return provider.Output{Text: "done"}, nil
		})
	}
	completed := map[string]bool{}
	ready := readyUnits(task.Plan.Units, completed)
	assertPatchError(t, e.runUnits(ctx, project, &task, ready), want)
	if want == "" {
		requireWorkflowSuccess(t, e.integrateUnits(ctx, project, &task, ready, completed))
		ready = readyUnits(task.Plan.Units, completed)
		requireWorkflowSuccess(t, e.runUnits(ctx, project, &task, ready))
		requireWorkflowSuccess(t, e.integrateUnits(ctx, project, &task, ready, completed))
		validateIntegratedUnitCommits(t, task)
		_, err := e.verificationChecks(ctx, project, &task)
		requireWorkflowSuccess(t, err)
		assertIntegratedPatchFiles(t, task.Worktree, files)
		if len(calls) != 2 || calls[0] != "a" || calls[1] != "b" {
			t.Fatalf("expected one call per dependent unit, got %v", calls)
		}
		return
	}
	assertRejectedUnitCheckpoint(t, e, project, &task, ready, want)
	assertTaintedPatchRepair(t, e, project, &task, ready, want)
	if len(calls) != 1 || calls[0] != "a" {
		t.Fatalf("rejected unit or invalid checkpoint advanced to another agent call: %v", calls)
	}
}

func assertIntegratedPatchFiles(t *testing.T, worktree string, files map[string][]string) {
	t.Helper()
	for _, paths := range files {
		for _, path := range paths {
			_, err := os.Stat(filepath.Join(worktree, path))
			requireWorkflowSuccess(t, err)
		}
	}
}

func assertRejectedUnitCheckpoint(t *testing.T, e *Engine, project model.Project, task *model.ExecutionPlan, ready []int, want string) {
	t.Helper()
	ctx := t.Context()
	rejected := task.Plan.Units[0]
	key := unitKey(task.ID, task.PlanVersion, rejected.ID)
	record, err := e.Store.Get(ctx, "units", key)
	requireWorkflowSuccess(t, err)
	saved, err := store.Decode[model.Unit](record)
	requireWorkflowSuccess(t, err)
	if saved.Stage != "running" || saved.Commit != "" || rejected.Commit == "" {
		t.Fatalf("out-of-scope commit advanced durable checkpoint: %+v", saved)
	}
	// Reproduce a bad completed checkpoint from the pre-fix worker. Recovery
	// must reject it without launching the next dependent unit or another agent.
	rejected.Stage = "complete"
	requireWorkflowSuccess(t, e.Store.Put(ctx, "units", key, rejected, record.Version))
	assertPatchError(t, e.runUnits(ctx, project, task, ready), want)
	assertPatchError(t, e.verify(ctx, project, task), "without a matching durable checkpoint")
	if _, err := e.Store.Get(ctx, "units", unitKey(task.ID, task.PlanVersion, "b")); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("dependent unit received a checkpoint: %v", err)
	}
}

func assertTaintedPatchRepair(t *testing.T, e *Engine, project model.Project, task *model.ExecutionPlan, ready []int, want string) {
	t.Helper()
	ctx := t.Context()
	// Simulate an older worker having already integrated a tainted checkpoint.
	requireWorkflowSuccess(t, e.integrateUnits(ctx, project, task, ready, map[string]bool{}))
	assertPatchError(t, e.verify(ctx, project, task), want)
	step := taskStep{Engine: e, ctx: ctx, project: project, task: *task}
	_, err := step.repair()
	assertPatchError(t, err, want)
}
