package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"whirlwind/internal/control"
	"whirlwind/internal/github"
	"whirlwind/internal/httpapi"
	"whirlwind/internal/model"
	"whirlwind/internal/store"
	"whirlwind/internal/workflow"
)

func TestSupervisorLogsDecisionStartAndServerRejection(t *testing.T) {
	var logOutput bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logOutput)
	t.Cleanup(func() { log.SetOutput(previous) })
	database, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	executor := localCommandExecutor{api: httpapi.New(database, nil, "")}
	_, err = executor.Execute(t.Context(), control.Request{
		Operation: "plan.review", PlanID: "test-plan", RequestID: "review-1",
		Payload: json.RawMessage(`{"action":"approve","feedback":"private feedback"}`),
	})
	if err == nil {
		t.Fatal("invalid approval unexpectedly succeeded")
	}
	for _, want := range []string{"started", "failed", "plan.review", "test-plan", "review-1", "approve", err.Error()} {
		if !strings.Contains(logOutput.String(), want) {
			t.Errorf("missing %q from command log: %q", want, logOutput.String())
		}
	}
	if strings.Contains(logOutput.String(), "private feedback") {
		t.Fatal("command log copied the request payload")
	}
}

func TestFinalizationInspectionForwardsDiffOffset(t *testing.T) {
	database, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	executor := localCommandExecutor{api: httpapi.New(database, nil, "")}
	_, err = executor.Execute(context.Background(), control.Request{Operation: "finalization.inspect", PlanID: "plan", DiffOffset: -1})
	if err == nil || !strings.Contains(err.Error(), "diff offset is outside the supported range") {
		t.Fatalf("inspection did not reject invalid diff offset: %v", err)
	}
}

func TestProjectSetupRetryTraversesSupervisorIPCAndCommandAdapter(t *testing.T) {
	ctx := context.Background()
	database, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	project := model.Project{ID: "project", Name: "Project", Path: t.TempDir(), Status: "error"}
	if err := database.Put(ctx, "projects", project.ID, project, 0); err != nil {
		t.Fatal(err)
	}
	if err := database.Put(ctx, "operations", "failed", model.Operation{Kind: "project_setup", Subject: project.ID, Stage: "failed", Error: "Qlty unavailable"}, 0); err != nil {
		t.Fatal(err)
	}
	engine := workflow.New(database, github.CLI{}, t.TempDir())
	api := httpapi.New(database, engine, "")
	dispatcher := control.SupervisorDispatcher{DB: database.DB, Commands: localCommandExecutor{api: api}}
	controlDirectory, err := os.MkdirTemp("/tmp", "whirlwind-setup-control-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(controlDirectory) })
	socket := filepath.Join(controlDirectory, "control.sock")
	server, err := control.Listen(socket, dispatcher)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	callCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	response, err := control.NewClient(socket).Call(callCtx, control.Request{RequestID: "retry", Operation: "project.setup.retry", ProjectID: project.ID, ExpectedVersion: 1, IdempotencyKey: "retry-1"})
	if err != nil {
		t.Fatalf("setup retry did not traverse supervisor command path: %v", err)
	}
	encoded, err := json.Marshal(response.Result)
	if err != nil {
		t.Fatal(err)
	}
	var receipt model.Record
	if err := json.Unmarshal(encoded, &receipt); err != nil {
		t.Fatal(err)
	}
	operation, err := store.Decode[model.Operation](receipt)
	if err != nil || operation.Kind != "project_setup" || operation.Subject != project.ID || operation.Stage != "queued" {
		t.Fatalf("supervisor did not return the durable retry operation: %+v (%v)", operation, err)
	}
}

func TestPortableEvidenceTraversesCommandAdapter(t *testing.T) {
	database, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	api := httpapi.New(database, workflow.New(database, github.CLI{}, t.TempDir()), "")
	dispatcher := control.SupervisorDispatcher{DB: database.DB, Commands: localCommandExecutor{api: api}}
	request := control.Request{RequestID: "evidence", Operation: "inspect.evidence", PlanID: "fixture", ExpectedVersion: 1,
		Payload: json.RawMessage(`{"commit":"0123456789abcdef0123456789abcdef01234567"}`)}
	response, err := dispatcher.Handle(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(response.Result)
	if err != nil {
		t.Fatal(err)
	}
	var bundle model.PortableEvidence
	if err := json.Unmarshal(raw, &bundle); err != nil {
		t.Fatal(err)
	}
	if bundle.Version != 1 || bundle.Status != "missing" || bundle.Reason != "delivery_unavailable" {
		t.Fatalf("unexpected evidence response: %s", raw)
	}
	request.Operation = "inspect.scope"
	response, err = dispatcher.Handle(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	raw, err = json.Marshal(response.Result)
	if err != nil {
		t.Fatal(err)
	}
	var scope model.PatchScopeReport
	if err := json.Unmarshal(raw, &scope); err != nil {
		t.Fatal(err)
	}
	if scope.Status != "unavailable" || scope.Reason != "candidate_unavailable" || scope.PlanVersion != 1 {
		t.Fatalf("unexpected patch scope response: %s", raw)
	}

	request.Payload = json.RawMessage(`{"commit":"0123456789abcdef0123456789abcdef01234567","project_id":"unknown"}`)
	if _, err := dispatcher.Handle(t.Context(), request); err == nil {
		t.Fatal("unexpected field accepted by the evidence command")
	}
}
