package workflow

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"testing"

	"whirlwind/internal/execution"
	"whirlwind/internal/model"
	"whirlwind/internal/process"
	"whirlwind/internal/provider"
)

func addFixturePatchContract(t *testing.T, e *Engine, draft model.ExecutionPlan, contract *model.PatchContract) model.ExecutionPlan {
	t.Helper()
	plan := *draft.Plan
	plan.PatchContract = contract
	plan.Where = []string{finalizerFixtureResultPath}
	for index := range plan.Units {
		plan.Units[index].AllowedPaths = plan.Where
	}
	content := RenderPlanDocument(plan)
	_, version := localStoredTask(t, e, draft.ID)
	if err := e.SaveLocalPlan(t.Context(), draft.ID, version, draft.PlanDocument.Hash, content); err != nil {
		t.Fatal(err)
	}
	draft, _ = localStoredTask(t, e, draft.ID)
	return draft
}

// This peer makes the fixture edit inside the same owned runtime used by
// Coding so that the supervisor can verify process cleanup at completion.
func runNativeContractCoder(ctx context.Context, in provider.Input, _ provider.Hooks) (provider.Output, error) {
	if in.Execution == nil || !execution.IsNonoLauncher(in.Execution.Launcher) {
		return provider.Output{}, errors.New("native Coding fixture requires a nono execution profile")
	}
	command, err := execution.Command(ctx, []string{
		"/bin/sh", "-c", `printf '%s\n' 'accepted result' > "$1"`, "write-contract-result", finalizerFixtureResultPath,
	}, *in.Execution)
	if err != nil {
		return provider.Output{}, err
	}
	var stderr bytes.Buffer
	command.Stderr = &stderr
	if err := process.Run(command); err != nil {
		return provider.Output{}, fmt.Errorf("write contract result in native Coding sandbox: %w: %s", err, stderr.String())
	}
	return provider.Output{Text: "done"}, nil
}

func TestPatchContractStandaloneVerificationAndScopedDelivery(t *testing.T) {
	check := model.Check{Name: "fixture-result", Command: []string{"sh", "-c", "test -s result.txt"}}
	contract := &model.PatchContract{Checks: []model.PatchRequirementCheck{{Requirement: "REQ-RESULT", Check: check.Name}}}
	e, plan, project, _ := parityDeliveryFixture(t, contract, check)
	ctx := t.Context()
	if plan.Plan.Approval.PatchBase != plan.Base {
		t.Fatal("approval did not pin the verified base")
	}
	var delivered provider.FinalizationResult
	e.Adapter = func(model.Provider) provider.Adapter {
		return connectionAdapterFunc(func(ctx context.Context, in provider.Input, h provider.Hooks) (provider.Output, error) {
			return runFinalizerIdempotenceAcceptance(ctx, in, h, project.Path, &delivered)
		})
	}
	for range 3 {
		requireWorkflowSuccess(t, e.Step(ctx, plan.ID))
	}
	saved, _ := localStoredTask(t, e, plan.ID)
	if saved.Stage != "complete" || saved.Delivery == nil || delivered.Tree != saved.Delivery.Tree {
		t.Fatalf("patch contract did not deliver the accepted tree: %+v", saved.Delivery)
	}
	if _, err := os.Stat(saved.Delivery.Worktree); !os.IsNotExist(err) {
		t.Fatalf("delivery worktree was not cleaned up: %v", err)
	}
	scope, err := e.InspectPatchScope(ctx, plan.ID, plan.PlanVersion, delivered.Commit)
	requireWorkflowSuccess(t, err)
	if scope.PatchContract != "receipt_matches" {
		t.Fatalf("delivered contract evidence is unavailable: %+v", scope)
	}
}

func TestPatchContractApprovalFreezesBaseAndRejectsUnknownCheck(t *testing.T) {
	check := model.Check{Name: "fixture-result", Command: []string{"sh", "-c", "test -s result.txt"}}
	e, draft := pendingCodingPairFixture(t, check)
	project, err := e.Project(t.Context(), draft.ProjectID)
	requireWorkflowSuccess(t, err)
	originalBase := submissionGit(t, project.Path, "rev-parse", "HEAD")
	contract := &model.PatchContract{Checks: []model.PatchRequirementCheck{{Requirement: "REQ-RESULT", Check: "unconfigured"}}}
	draft = addFixturePatchContract(t, e, draft, contract)
	_, version := localStoredTask(t, e, draft.ID)
	err = e.ReviewLocalPlan(t.Context(), draft.ID, version, "approve", draft.PlanDocument.Hash, "")
	assertPatchError(t, err, "must identify one baseline policy command")
	contract.Checks[0].Check = check.Name
	draft = addFixturePatchContract(t, e, draft, contract)
	approved := approveCodingPair(t, e, draft)
	if approved.Plan.Approval.PatchBase != originalBase {
		t.Fatalf("saved base = %s, want %s", approved.Plan.Approval.PatchBase, originalBase)
	}
	submissionGit(t, project.Path, "commit", "-m", "Move branch after approval", "--allow-empty", "--no-gpg-sign")
	base, err := e.codingBase(t.Context(), project, &approved)
	requireWorkflowSuccess(t, err)
	if base != originalBase {
		t.Fatalf("Coding base followed unapproved branch movement: %s", base)
	}
}
