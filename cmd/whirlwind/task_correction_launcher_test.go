package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"whirlwind/internal/control"
	"whirlwind/internal/model"
	"whirlwind/internal/store"
	"whirlwind/internal/workflow"
)

func TestTaskCorrectionThroughLauncher(t *testing.T) {
	if os.Getenv("WHIRLWIND_TEST_SEEDED_PTY") != "1" {
		t.Skip("set WHIRLWIND_TEST_SEEDED_PTY=1 for the shipped-launcher socket test")
	}
	ctx := t.Context()
	state, home := startStoppedTestLauncher(t, `version: 1
mode: agentic
workers: {stopped: true}
providers:
  - {id: fixture, name: Fixture, kind: acp, command: ["true"], capabilities: [ideate, plan, code, review, finalizer]}
agents:
  ideate: [{provider: fixture, model: fixture}]
  plan: [{provider: fixture, model: fixture}]
  code: [{provider: fixture, model: fixture}]
  review: [{provider: fixture, model: fixture}]
  finalizer: [{provider: fixture, model: fixture}]
`)
	db := openSeededTerminalStore(t, state)
	engine := workflow.New(db, nil, state)
	engine.PlansRoot = filepath.Join(home, ".whirlwind", "plans")
	repo := filepath.Join(state, "fixture-repo")
	mustSeedTerminal(t, os.Mkdir(repo, 0700))
	rules, policyHash := seedTerminalRepository(t, repo)
	project := model.Project{ID: "correction-project", Name: "Correction Fixture", Path: repo, Policy: rules, PolicyHash: policyHash}
	mustSeedTerminal(t, db.Put(ctx, "projects", project.ID, project, 0))

	socket := control.SocketPath(state)
	affected := seedApprovedCorrectionTask(t, db, engine, socket, project, "affected-plan")
	unrelated := seedApprovedCorrectionTask(t, db, engine, socket, project, "unrelated-plan")
	affected.Stage, affected.ResumeStage = "waiting_quota", "review"
	affected.Wait = &model.ExecutionPlanWait{Kind: "quota", PlanVersion: 1, Reason: "Fixture provider quota exhausted"}
	mustSeedTerminal(t, db.Put(ctx, "execution_plans", affected.ID, affected, 3))

	read := func(kind, id string) model.Record {
		t.Helper()
		record, err := db.Get(ctx, kind, id)
		mustSeedTerminal(t, err)
		return record
	}
	before, other := read("execution_plans", affected.ID), read("execution_plans", unrelated.ID)
	frozen, otherFrozen := read("plan_versions", affected.ID+":1"), read("plan_versions", unrelated.ID+":1")
	evidence := read("verification", affected.VerificationID)
	otherEvidence := read("verification", unrelated.VerificationID)
	doc := correctionDocument(t, socket, affected.ID)
	edited := strings.Replace(doc.Content, fixtureDraftTitle, fixtureEditedTitle, 1)
	edited = strings.Replace(edited, "result.txt contains correct.", "result.txt contains exactly one line with the expected fixture value.", 1)
	payload, err := json.Marshal(map[string]string{"content": edited})
	mustSeedTerminal(t, err)
	save := control.Request{RequestID: "save-while-active", Operation: "plan.document.save", ProjectID: project.ID,
		PlanID: affected.ID, ExpectedVersion: before.Version, ContentHash: doc.Hash, Payload: payload}
	assertCorrectionCommand(t, socket, save, "explicitly pause")
	if got := read("execution_plans", affected.ID); !reflect.DeepEqual(got, before) {
		t.Fatalf("refused active save changed the affected plan: %+v", got)
	}

	assertCorrectionCommand(t, socket, control.Request{RequestID: "pause-affected", Operation: "plan.pause",
		ProjectID: project.ID, PlanID: affected.ID, ExpectedVersion: before.Version}, "")
	paused := read("execution_plans", affected.ID)
	save.RequestID = "save-stale-version"
	assertCorrectionCommand(t, socket, save, store.ErrConflict.Error())
	save.RequestID, save.ExpectedVersion, save.ContentHash = "save-stale-hash", paused.Version, "outdated-document-hash"
	assertCorrectionCommand(t, socket, save, store.ErrConflict.Error())
	if got := read("execution_plans", affected.ID); !reflect.DeepEqual(got, paused) {
		t.Fatalf("stale save changed the affected plan: %+v", got)
	}
	save.RequestID, save.ContentHash = "save-current", doc.Hash
	assertCorrectionCommand(t, socket, save, "")

	revision := read("execution_plans", affected.ID)
	current, err := store.Decode[model.ExecutionPlan](revision)
	mustSeedTerminal(t, err)
	revised := correctionDocument(t, socket, affected.ID)
	if revision.Version != paused.Version+1 || current.PlanVersion != affected.PlanVersion+1 ||
		current.Stage != "plan_approval" || current.Plan == nil || current.Plan.Approval != nil || current.ChecksPassed || current.Approved ||
		current.ReviewedCommit != "" || current.ReviewID != "" || current.VerificationID != "" || current.Wait != nil ||
		revised.Content != edited || revised.Hash == doc.Hash || revised.ApprovedHash != "" {
		t.Fatalf("correction did not require fresh approval and evidence: %+v, document %+v", current, revised)
	}
	if _, err := db.Get(ctx, "plan_versions", affected.ID+":2"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("save created a frozen approval: %v", err)
	}
	queue := control.Request{Operation: control.RoleQueuePushOperation, ProjectID: project.ID,
		Payload: json.RawMessage(`{"queue":"coding_tasks"}`)}
	queue.RequestID, queue.PlanID, queue.ExpectedVersion = "revised-before-approval", affected.ID, revision.Version
	assertCorrectionCommand(t, socket, queue, store.ErrConflict.Error())

	approve := control.Request{RequestID: "approve-outdated-content", Operation: "plan.approve",
		ProjectID: project.ID, PlanID: affected.ID, ExpectedVersion: revision.Version, ContentHash: doc.Hash}
	assertCorrectionCommand(t, socket, approve, store.ErrConflict.Error())
	approve.RequestID, approve.ContentHash = "approve-corrected-content", revised.Hash
	assertCorrectionCommand(t, socket, approve, "")
	corrected := terminalFixtureRecord[model.ExecutionPlan](t, db, "execution_plans", affected.ID, revision.Version+1)
	if corrected.Stage != "coding" || corrected.PlanVersion != current.PlanVersion ||
		corrected.PlanDocument == nil || corrected.PlanDocument.ApprovedHash != revised.Hash ||
		corrected.Plan == nil || corrected.Plan.Approval == nil || corrected.Plan.Approval.DocumentHash != revised.Hash ||
		corrected.ChecksPassed || corrected.Approved || corrected.ReviewID != "" || corrected.VerificationID != "" {
		t.Fatalf("reapproval reused stale evidence or failed to bind the revision: %+v", corrected)
	}
	queue.RequestID, queue.ExpectedVersion = "corrected-queue", revision.Version+1
	assertCorrectionCommand(t, socket, queue, "")
	queue.RequestID, queue.PlanID, queue.ExpectedVersion = "unrelated-queue", unrelated.ID, other.Version
	assertCorrectionCommand(t, socket, queue, "")

	for _, saved := range []struct {
		kind   string
		record model.Record
	}{
		{"execution_plans", other}, {"plan_versions", frozen}, {"plan_versions", otherFrozen},
		{"verification", evidence}, {"verification", otherEvidence},
	} {
		if got := read(saved.kind, saved.record.ID); !reflect.DeepEqual(got, saved.record) {
			t.Errorf("correction modified %s/%s", saved.kind, saved.record.ID)
		}
	}
}

func seedApprovedCorrectionTask(t *testing.T, db *store.Store, engine *workflow.Engine, socket string, project model.Project, id string) model.ExecutionPlan {
	t.Helper()
	ctx := t.Context()
	task := model.ExecutionPlan{
		ID: id, ProjectID: project.ID, Mode: model.AgenticMode, PlanVersion: 1,
		Issue: model.Issue{Title: fixtureDraftTitle}, Plan: seededTerminalSpecification(),
		Selection: &model.SelectionAuthorization{CandidateID: id + "-selection", CandidateVersion: 1, SelectedAt: terminalFixtureRunStart},
	}
	mustSeedTerminal(t, engine.WriteLocalPlan(ctx, project, &task))
	mustSeedTerminal(t, db.Put(ctx, "execution_plans", id, task, 0))
	assertCorrectionCommand(t, socket, control.Request{RequestID: "approve-" + id, Operation: "plan.approve",
		PlanID: id, ProjectID: project.ID, ExpectedVersion: 1, ContentHash: task.PlanDocument.Hash}, "")
	task = terminalFixtureRecord[model.ExecutionPlan](t, db, "execution_plans", id, 2)
	task.ChecksPassed, task.Approved = true, true
	task.ReviewedCommit, task.ReviewID, task.VerificationID = "fixture-commit", id+"-review", id+"-verification"
	mustSeedTerminal(t, db.Put(ctx, "verification", task.VerificationID,
		map[string]any{"plan_id": id, "plan_version": 1, "passed": true}, 0))
	mustSeedTerminal(t, db.Put(ctx, "execution_plans", id, task, 2))
	return task
}

func correctionDocument(t *testing.T, socket, id string) workflow.PlanDocumentView {
	t.Helper()
	response := assertCorrectionCommand(t, socket, control.Request{RequestID: "read-" + id, Operation: "plan.document.read", PlanID: id}, "")
	body, err := json.Marshal(response.Result)
	mustSeedTerminal(t, err)
	var view workflow.PlanDocumentView
	mustSeedTerminal(t, json.Unmarshal(body, &view))
	return view
}

func assertCorrectionCommand(t *testing.T, socket string, request control.Request, wantError string) control.Response {
	t.Helper()
	if request.Operation != "plan.document.read" {
		request.IdempotencyKey = request.RequestID
	}
	response := callLauncherCommand(t, socket, request)
	if response.RequestID != request.RequestID ||
		(wantError == "" && response.Error != "") || !strings.Contains(response.Error, wantError) {
		t.Fatalf("%s: got %+v, want error %q", request.RequestID, response, wantError)
	}
	return response
}
