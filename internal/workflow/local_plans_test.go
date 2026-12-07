package workflow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

const (
	localPlanObjective  = "Improve result"
	localPlanResultFile = "result.txt"
)

func localPlanFixture(t *testing.T) (*Engine, model.ExecutionPlan) {
	t.Helper()
	e, task, _ := testEngine(t)
	e.PlansRoot = filepath.Join(t.TempDir(), "plan_versions")
	task.Mode = model.AgenticMode
	task.Plan = &model.PlanSpecification{Objective: localPlanObjective, What: "Change result.txt", Why: "Current result is incomplete", Benefit: "Result becomes useful", Where: []string{localPlanResultFile}, Scope: []string{"Correct the generated result value."}, Exclusions: []string{"Do not change the result file format."}, Steps: []string{"Add a failing result assertion.", "Fix result generation and run repository checks."}, RepositoryTestInventory: "None configured: inspected go.mod and CI workflows.", RepositoryBuildInventory: "None configured: inspected go.mod and CI workflows.", Checks: []model.Check{{Name: "result-regression", Command: []string{"go", "test", "./..."}}}, AcceptanceCriteria: []string{"result is correct"}, Requirements: []model.Requirement{{ID: "REQ-RESULT", Outcome: "The result contains the expected value.", EvidenceMethod: "Run TestResultContainsExpectedValue"}}, Units: []model.Unit{{ID: "main", Objective: "Write failing test, implement result, run checks", AllowedPaths: []string{localPlanResultFile}}}}
	project, err := e.Project(context.Background(), task.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.WriteLocalPlan(context.Background(), project, &task); err != nil {
		t.Fatal(err)
	}
	r, _ := e.Store.Get(context.Background(), "execution_plans", task.ID)
	if err := e.Store.Put(context.Background(), "execution_plans", task.ID, task, r.Version); err != nil {
		t.Fatal(err)
	}
	return e, task
}

func localStoredTask(t *testing.T, e *Engine, id string) (model.ExecutionPlan, int) {
	t.Helper()
	r, err := e.Store.Get(context.Background(), "execution_plans", id)
	if err != nil {
		t.Fatal(err)
	}
	task, err := store.Decode[model.ExecutionPlan](r)
	if err != nil {
		t.Fatal(err)
	}
	return task, r.Version
}

func TestLocalPlanApprovalBindsCurrentDocumentAndVersion(t *testing.T) {
	ctx := context.Background()
	e, task := localPlanFixture(t)
	view, err := e.ReadLocalPlan(ctx, task.ID)
	if err != nil || view.Hash == "" || view.Plan.Objective != localPlanObjective {
		t.Fatalf("read plan: %+v %v", view, err)
	}
	_, version := localStoredTask(t, e, task.ID)
	if err := e.ReviewLocalPlan(ctx, task.ID, version-1, "approve", view.Hash, ""); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("stale version accepted: %v", err)
	}
	if err := e.ReviewLocalPlan(ctx, task.ID, version, "approve", "stale-hash", ""); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("stale hash accepted: %v", err)
	}
	if err := e.ReviewLocalPlan(ctx, task.ID, version, "approve", view.Hash, ""); err != nil {
		t.Fatal(err)
	}
	approved, _ := localStoredTask(t, e, task.ID)
	if approved.Stage != "coding" || approved.PlanDocument.ApprovedHash != view.Hash || approved.PlanDocument.ApprovedAt == "" {
		t.Fatalf("approval not recorded: %+v", approved)
	}
	if err := e.ValidateLocalPlan(ctx, approved); err != nil {
		t.Fatal(err)
	}
	snapshot, err := e.Store.Get(ctx, "plan_versions", task.ID+":1")
	if err != nil {
		t.Fatal(err)
	}
	plan, _ := store.Decode[model.PlanSpecification](snapshot)
	if plan.Objective != view.Plan.Objective {
		t.Fatal("approved snapshot not saved")
	}
	if err := e.ReviewLocalPlan(ctx, task.ID, version, "approve", view.Hash, ""); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("duplicate approval accepted: %v", err)
	}
}

func TestNewLocalPlanUsesPersistedRepositoryTimestampName(t *testing.T) {
	e, task := localPlanFixture(t)
	if task.PlanDocument.CreatedAt == "" || task.PlanDocument.RepoName == "" || task.PlanDocument.PlanVersion != task.PlanVersion {
		t.Fatalf("plan identity was not persisted: %+v", task.PlanDocument)
	}
	if filepath.Dir(task.PlanDocument.Path) != e.PlansRoot || !strings.HasPrefix(filepath.Base(task.PlanDocument.Path), task.PlanDocument.RepoName+"_") || filepath.Ext(task.PlanDocument.Path) != ".md" {
		t.Fatalf("new plan does not use repository_timestamp.md at the plans root: %q", task.PlanDocument.Path)
	}
}

func TestLegacyCodingPlanPausesForExplicitRequirementApproval(t *testing.T) {
	ctx := context.Background()
	e, task, _ := testEngine(t)
	e.PlansRoot = filepath.Join(t.TempDir(), "plan_versions")
	task.Mode = model.PersonalMode
	task.PlanVersion = 1
	task.Stage = "coding"
	task.Plan = &model.PlanSpecification{Objective: "Retain legacy result", What: "Keep result", Why: "Legacy records need review", Benefit: "No work is lost", Where: []string{localPlanResultFile}, AcceptanceCriteria: []string{"The result retains its prior value."}, Units: []model.Unit{{ID: "main", Objective: "Preserve result", AllowedPaths: []string{localPlanResultFile}}}}
	_, existingVersion := localStoredTask(t, e, task.ID)
	if err := e.Store.Put(ctx, "execution_plans", task.ID, task, existingVersion); err != nil {
		t.Fatal(err)
	}
	if err := e.ValidateLocalPlan(ctx, task); err != nil {
		t.Fatal(err)
	}
	updated, version := localStoredTask(t, e, task.ID)
	if updated.Stage != "plan_approval" || updated.PlanDocument == nil || updated.PlanDocument.ApprovedHash != "" || len(updated.Plan.Requirements) != 1 || !strings.HasPrefix(updated.Plan.Requirements[0].ID, "LEGACY-") || !strings.HasPrefix(updated.Plan.Requirements[0].EvidenceMethod, "PENDING") {
		t.Fatalf("legacy work was not preserved for explicit review: %+v", updated)
	}
	view, err := e.ReadLocalPlan(ctx, task.ID)
	if err != nil || !strings.Contains(view.Content, "PENDING HUMAN REVIEW") {
		t.Fatalf("pending legacy evidence is not visible in review: %v", err)
	}
	if err := e.ReviewLocalPlan(ctx, task.ID, version, "approve", view.Hash, ""); err == nil {
		t.Fatal("pending legacy criteria received coding approval")
	}
}

// Catches file-driven revocation, lost acceptance evidence, and execution using
// edited bytes instead of the immutable approved specification.
func TestLocalPlanExternalChangesPreserveActiveApproval(t *testing.T) {
	for _, change := range []string{"modified", "malformed", "deleted"} {
		t.Run(change, func(t *testing.T) {
			assertExternalPlanChangePreservesActiveApproval(t, change)
		})
	}
}

func assertExternalPlanChangePreservesActiveApproval(t *testing.T, change string) {
	t.Helper()
	ctx := context.Background()
	e, task := localPlanFixture(t)
	view, err := e.ReadLocalPlan(ctx, task.ID)
	requireWorkflowSuccess(t, err)
	_, version := localStoredTask(t, e, task.ID)
	requireWorkflowSuccess(t, e.ReviewLocalPlan(ctx, task.ID, version, "approve", view.Hash, ""))
	approved, version := localStoredTask(t, e, task.ID)
	approved.ChecksPassed, approved.Approved, approved.Score = true, true, 100
	approved.VerificationID, approved.ReviewID, approved.ReviewedCommit = "verification", "review", "commit"
	approved.Approval = &model.Provenance{Task: task.ID, PlanVersion: 1}
	requireWorkflowSuccess(t, e.Store.Put(ctx, "execution_plans", task.ID, approved, version))
	approved, version = localStoredTask(t, e, task.ID)
	frozen, err := e.Store.Get(ctx, "plan_versions", task.ID+":1")
	requireWorkflowSuccess(t, err)
	stopped := false
	e.running[task.ID] = func() { stopped = true }
	edited := strings.Replace(view.Content, localPlanObjective, "Unapproved result", 1)
	switch change {
	case "modified":
		err = os.WriteFile(view.Path, []byte(edited), 0600)
	case "malformed":
		err = os.WriteFile(view.Path, []byte("not a valid plan"), 0600)
	case "deleted":
		err = os.Remove(view.Path)
	}
	requireWorkflowSuccess(t, err)
	currentView, readErr := e.ReadLocalPlan(ctx, task.ID)
	if change == "modified" && (readErr != nil || currentView.Content != edited || currentView.Hash == view.Hash || currentView.ApprovedHash != view.Hash) {
		t.Fatalf("editable view lost external edits or frozen identity: %+v %v", currentView, readErr)
	}
	if err := e.ValidateLocalPlan(ctx, approved); err != nil {
		t.Fatalf("external %s blocked approved execution: %v", change, err)
	}
	current, currentVersion := localStoredTask(t, e, task.ID)
	if currentVersion != version || !reflect.DeepEqual(current, approved) || stopped {
		t.Fatalf("external %s changed approval/evidence or stopped execution: v%d stopped=%v", change, currentVersion, stopped)
	}
	assertFrozenApprovalUnchanged(t, ctx, e.Store, task.ID, frozen.Data)
}

func TestLocalPlanRevisionAndRejection(t *testing.T) {
	for _, action := range []string{"revise", "reject"} {
		t.Run(action, func(t *testing.T) {
			e, task := localPlanFixture(t)
			_, version := localStoredTask(t, e, task.ID)
			if err := e.ReviewLocalPlan(context.Background(), task.ID, version, action, task.PlanDocument.Hash, "Cover retry behavior"); err != nil {
				t.Fatal(err)
			}
			changed, _ := localStoredTask(t, e, task.ID)
			if action == "reject" && changed.Stage != "cancelled" {
				t.Fatalf("reject did not cancel: %+v", changed)
			}
			if action == "revise" && (changed.Stage != "planning" || changed.PlanVersion != task.PlanVersion+1 || changed.PlanDocument != nil || !strings.Contains(changed.Issue.Body, "Cover retry behavior") || !strings.Contains(changed.Issue.Body, task.Issue.Body)) {
				t.Fatalf("revision lost objective or feedback: %+v", changed)
			}
		})
	}
}

func TestLocalPlanRejectsSymlinksAndArbitraryPaths(t *testing.T) {
	e, task := localPlanFixture(t)
	outside := filepath.Join(t.TempDir(), "outside.md")
	if err := os.WriteFile(outside, []byte("private data"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(task.PlanDocument.Path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, task.PlanDocument.Path); err != nil {
		t.Fatal(err)
	}
	if _, err := e.ReadLocalPlan(context.Background(), task.ID); err == nil {
		t.Fatal("symlink document read")
	}
	task.PlanDocument.Path = outside
	_, version := localStoredTask(t, e, task.ID)
	if err := e.Store.Put(context.Background(), "execution_plans", task.ID, task, version); err != nil {
		t.Fatal(err)
	}
	if _, err := e.ReadLocalPlan(context.Background(), task.ID); err == nil {
		t.Fatal("arbitrary stored path read")
	}
}

func TestLocalPlanApprovalRejectsOutOfPolicyEdits(t *testing.T) {
	e, task := localPlanFixture(t)
	project, _ := e.Project(context.Background(), task.ProjectID)
	project.Policy.AllowedPaths = []string{localPlanResultFile}
	r, _ := e.Store.Get(context.Background(), "projects", project.ID)
	if err := e.Store.Put(context.Background(), "projects", project.ID, project, r.Version); err != nil {
		t.Fatal(err)
	}
	view, _ := e.ReadLocalPlan(context.Background(), task.ID)
	if err := os.WriteFile(view.Path, []byte(strings.ReplaceAll(view.Content, "`result.txt`", "`outside.txt`")), 0600); err != nil {
		t.Fatal(err)
	}
	edited, err := e.ReadLocalPlan(context.Background(), task.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, version := localStoredTask(t, e, task.ID)
	if err := e.ReviewLocalPlan(context.Background(), task.ID, version, "approve", edited.Hash, ""); err == nil {
		t.Fatal("out of policy edited scope approved")
	}
}

func TestLocalPlanRetryRecoversPublishedDocumentBeforeTaskCommit(t *testing.T) {
	ctx := context.Background()
	e, task := localPlanFixture(t)
	path := task.PlanDocument.Path
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	edited := strings.Replace(string(content), localPlanObjective, "User retained objective", 1)
	if err := os.WriteFile(path, []byte(edited), 0600); err != nil {
		t.Fatal(err)
	}
	// The document reached disk, but the corresponding task transition did not.
	task.Stage, task.PlanDocument = "planning", nil
	task.Plan = nil
	_, version := localStoredTask(t, e, task.ID)
	if err := e.Store.Put(ctx, "execution_plans", task.ID, task, version); err != nil {
		t.Fatal(err)
	}
	// Recovery must use durable document identity, not an Engine-local cache.
	if err := e.Store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := store.Open(filepath.Join(e.Root, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	restarted := New(reopened, e.GitHub, e.Root)
	restarted.PlansRoot = e.PlansRoot
	e = restarted
	project, err := e.Project(ctx, task.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	retry, version := localStoredTask(t, e, task.ID)
	retry.Plan = &model.PlanSpecification{Objective: "Different retry output", Why: "retry", Benefit: "retry benefit", Where: []string{localPlanResultFile}, AcceptanceCriteria: []string{"retry criteria"}, Units: []model.Unit{{ID: "main", Objective: "retry output", AllowedPaths: []string{localPlanResultFile}}}}
	if err := e.WriteLocalPlan(ctx, project, &retry); err != nil {
		t.Fatal(err)
	}
	if retry.Stage != "plan_approval" || retry.Plan.Objective != "User retained objective" || retry.PlanDocument.Path != path || retry.PlanDocument.Hash != localPlanHash(edited) || retry.PlanDocument.ApprovedHash != "" {
		t.Fatalf("orphan edits not recovered into unapproved task: %+v", retry)
	}
	if err := e.Store.Put(ctx, "execution_plans", retry.ID, retry, version); err != nil {
		t.Fatal(err)
	}
	view, err := e.ReadLocalPlan(ctx, retry.ID)
	if err != nil || view.Content != edited {
		t.Fatalf("recovered document changed: %+v %v", view, err)
	}
	_, version = localStoredTask(t, e, retry.ID)
	if err := e.ReviewLocalPlan(ctx, retry.ID, version, "approve", view.Hash, ""); err != nil {
		t.Fatal(err)
	}
}

func TestLocalPlanPublicationRetainsIdentityWhenRequestBatchIsDiscarded(t *testing.T) {
	ctx := context.Background()
	e, task := localPlanFixture(t)
	project, err := e.Project(ctx, task.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	task.PlanVersion++
	task.PlanDocument = nil
	retry := task
	staged, _ := store.Stage(ctx)
	if err := e.WriteLocalPlan(staged, project, &task); err != nil {
		t.Fatal(err)
	}
	path := task.PlanDocument.Path
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	edited := strings.Replace(string(content), localPlanObjective, "Preserve staged publication", 1)
	if err := os.WriteFile(path, []byte(edited), 0600); err != nil {
		t.Fatal(err)
	}
	// The request never commits; the next supervisor retries from prior state.
	restarted := New(e.Store, e.GitHub, e.Root)
	restarted.PlansRoot = e.PlansRoot
	if err := restarted.WriteLocalPlan(ctx, project, &retry); err != nil {
		t.Fatal(err)
	}
	if retry.PlanDocument.Path != path || retry.Plan.Objective != "Preserve staged publication" || retry.PlanDocument.Hash != localPlanHash(edited) {
		t.Fatalf("discarded request lost published edits: path=%q objective=%q", retry.PlanDocument.Path, retry.Plan.Objective)
	}
}

func TestLocalPlanPolicyInvalidationRemainsApprovableAfterFailureHandler(t *testing.T) {
	ctx := context.Background()
	e, task := localPlanFixture(t)
	view, err := e.ReadLocalPlan(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, version := localStoredTask(t, e, task.ID)
	if err := e.ReviewLocalPlan(ctx, task.ID, version, "approve", view.Hash, ""); err != nil {
		t.Fatal(err)
	}
	approved, taskVersion := localStoredTask(t, e, task.ID)
	oldWorkspace := t.TempDir()
	artifact := filepath.Join(oldWorkspace, "previous-attempt.txt")
	if err := os.WriteFile(artifact, []byte("previous attempt"), 0600); err != nil {
		t.Fatal(err)
	}
	approved.Worktree, approved.Branch, approved.Base = oldWorkspace, "old-candidate", "old-base"
	if err := e.Store.Put(ctx, "execution_plans", task.ID, approved, taskVersion); err != nil {
		t.Fatal(err)
	}
	project, err := e.Project(ctx, task.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	project.PolicyHash = "changed-policy"
	record, err := e.Store.Get(ctx, "projects", project.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Store.Put(ctx, "projects", project.ID, project, record.Version); err != nil {
		t.Fatal(err)
	}
	err = e.ValidateLocalPlan(ctx, approved)
	if err == nil {
		t.Fatal("changed approval accepted")
	}
	e.fail(ctx, task.ID, err)
	current, version := localStoredTask(t, e, task.ID)
	if current.Stage != "plan_approval" {
		t.Fatalf("failure handler hid pending approval: %+v", current)
	}
	view, err = e.ReadLocalPlan(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.ReviewLocalPlan(ctx, task.ID, version, "approve", view.Hash, ""); err != nil {
		t.Fatalf("edited approval cannot recover: %v", err)
	}
	reapproved, _ := localStoredTask(t, e, task.ID)
	if reapproved.PlanVersion <= approved.PlanVersion || reapproved.Worktree != "" ||
		reapproved.Branch != "" || reapproved.Base != "" {
		t.Fatalf("fresh approval inherited the prior workspace: version=%d path=%q branch=%q base=%q",
			reapproved.PlanVersion, reapproved.Worktree, reapproved.Branch, reapproved.Base)
	}
	if _, err := os.Stat(artifact); err != nil {
		t.Fatalf("previous run evidence was removed: %v", err)
	}
}

func TestLocalPlanCyclePreservesRunningApprovedTaskAfterExternalEdit(t *testing.T) {
	ctx := context.Background()
	e, task := localPlanFixture(t)
	defer e.background.Wait()
	view, err := e.ReadLocalPlan(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, version := localStoredTask(t, e, task.ID)
	if err := e.ReviewLocalPlan(ctx, task.ID, version, "approve", view.Hash, ""); err != nil {
		t.Fatal(err)
	}
	run, cancel := context.WithCancel(ctx)
	defer cancel()
	e.running[task.ID] = cancel
	if err := os.WriteFile(view.Path, []byte(strings.Replace(view.Content, localPlanObjective, "Edited live objective", 1)), 0600); err != nil {
		t.Fatal(err)
	}
	e.runCycle(ctx, "", time.Now().Add(time.Hour))
	select {
	case <-run.Done():
		t.Fatal("external edit cancelled approved execution")
	default:
	}
	current, _ := localStoredTask(t, e, task.ID)
	if current.Stage != "coding" || current.PlanDocument.ApprovedHash != view.Hash || current.Plan.Specification != view.Content {
		t.Fatalf("cycle changed frozen execution authorization: %+v", current)
	}
}

func TestLocalPlanStalePolicyValidationCannotReviveCancelledTask(t *testing.T) {
	ctx := context.Background()
	e, task := localPlanFixture(t)
	view, err := e.ReadLocalPlan(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, version := localStoredTask(t, e, task.ID)
	if err := e.ReviewLocalPlan(ctx, task.ID, version, "approve", view.Hash, ""); err != nil {
		t.Fatal(err)
	}
	stale, version := localStoredTask(t, e, task.ID)
	cancelled, _ := localStoredTask(t, e, task.ID)
	cancelled.Stage = "cancelled"
	if err := e.Store.Put(ctx, "execution_plans", task.ID, cancelled, version); err != nil {
		t.Fatal(err)
	}
	stale.PlanDocument.PolicyHash = "outdated-policy"
	if err := e.ValidateLocalPlan(ctx, stale); err == nil {
		t.Fatal("stale approval accepted")
	}
	current, _ := localStoredTask(t, e, task.ID)
	if current.Stage != "cancelled" {
		t.Fatalf("stale policy validation resurrected cancelled task: %+v", current)
	}
}

// Catches trusting mutable task fields or an approval hash without frozen bytes.
func TestLocalPlanValidationRejectsChangedSnapshot(t *testing.T) {
	for _, change := range []string{"task-plan", "hash", "version"} {
		t.Run(change, func(t *testing.T) {
			ctx := context.Background()
			e, task := localPlanFixture(t)
			view, err := e.ReadLocalPlan(ctx, task.ID)
			requireWorkflowSuccess(t, err)
			_, version := localStoredTask(t, e, task.ID)
			requireWorkflowSuccess(t, e.ReviewLocalPlan(ctx, task.ID, version, "approve", view.Hash, ""))
			approved, version := localStoredTask(t, e, task.ID)
			switch change {
			case "task-plan":
				approved.Plan.Objective = "Unapproved objective"
			case "hash":
				approved.PlanDocument.ApprovedHash = "unapproved-hash"
			case "version":
				approved.PlanVersion++
			}
			requireWorkflowSuccess(t, e.Store.Put(ctx, "execution_plans", task.ID, approved, version))
			if err := e.ValidateLocalPlan(ctx, approved); err == nil {
				t.Fatal("changed frozen identity accepted")
			}
		})
	}
}

func TestLocalPlanPathAcceptsDottedProjectID(t *testing.T) {
	e := &Engine{PlansRoot: t.TempDir()}
	task := model.ExecutionPlan{ProjectID: "nirmalhk7.github.io", ID: "plan-example", PlanVersion: 1}
	_, relative, err := e.localPlanLocation(task)
	if want := filepath.Join("nirmalhk7.github.io", "plan-example", "v1.md"); err != nil || relative != want {
		t.Fatalf("local plan path = %q, want %q: %v", relative, want, err)
	}
}
