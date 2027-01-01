package control

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

const (
	ipcFixtureSocketFile = "control.sock"
)

type testDispatcher struct{}

func (testDispatcher) Handle(_ context.Context, request Request) (Response, error) {
	return Response{RequestID: request.RequestID, Result: request.Operation}, nil
}

func TestLocalSocketIsPrivateAndCorrelatesNamedCommands(t *testing.T) {
	base, err := os.MkdirTemp("/tmp", "ww-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	path := filepath.Join(base, "control", ipcFixtureSocketFile)
	server, err := Listen(path, testDispatcher{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("socket mode = %o, want 600", info.Mode().Perm())
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	response, err := NewClient(path).Call(ctx, Request{RequestID: "request-1", Operation: "inspect.snapshot"})
	if err != nil {
		t.Fatal(err)
	}
	if response.RequestID != "request-1" || response.Result != "inspect.snapshot" {
		t.Fatalf("unexpected response: %+v", response)
	}
}

func TestLocalSocketRejectsUnknownOperationsBeforeDispatch(t *testing.T) {
	base, err := os.MkdirTemp("/tmp", "ww-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	path := filepath.Join(base, "control", ipcFixtureSocketFile)
	server, err := Listen(path, testDispatcher{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := NewClient(path).Call(ctx, Request{RequestID: "request-2", Operation: "raw.http"}); err == nil {
		t.Fatal("unknown raw operation was accepted")
	}
}

func TestLocalSocketAllowsVersionedDirectionReconsideration(t *testing.T) {
	base, err := os.MkdirTemp("/tmp", "ww-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	path := filepath.Join(base, "control", ipcFixtureSocketFile)
	server, err := Listen(path, testDispatcher{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	request := Request{RequestID: "reconsider-request", Operation: "direction.reconsider", ProjectID: "project-a", ResourceID: "direction-a", ExpectedVersion: 7, IdempotencyKey: "reconsider-once", Payload: []byte(`{"project_id":"project-a","reason":"The project goal changed."}`)}
	response, err := NewClient(path).Call(ctx, request)
	if err != nil || response.RequestID != request.RequestID || response.Result != request.Operation {
		t.Fatalf("named human reconsideration command was not dispatched: %+v %v", response, err)
	}
}

func TestFinalizationDiffCursorIsBounded(t *testing.T) {
	for _, offset := range []int64{-1, maxDiffCursor + 1} {
		if err := validateRequest(Request{RequestID: "diff", Operation: "finalization.inspect", DiffOffset: offset}); err == nil {
			t.Errorf("finalization diff offset %d was accepted", offset)
		}
	}
}

func TestSingleProposalDeleteRequiresVersionAndRetryIdentity(t *testing.T) {
	request := Request{RequestID: "delete-proposal", Operation: "direction.delete", ResourceID: "proposal", ExpectedVersion: 3, IdempotencyKey: "delete-once"}
	if err := validateRequest(request); err != nil {
		t.Fatalf("versioned proposal delete unavailable: %v", err)
	}
	request.ExpectedVersion = 0
	if err := validateRequest(request); err == nil {
		t.Fatal("unversioned delete accepted")
	}
	request.ExpectedVersion = 3
	request.IdempotencyKey = ""
	if err := validateRequest(request); err == nil {
		t.Fatal("delete without retry identity accepted")
	}
}

func TestProjectSetupRetryIsAValidVersionedSupervisorCommand(t *testing.T) {
	request := Request{RequestID: "setup-retry", Operation: "project.setup.retry", ProjectID: "project-a", ExpectedVersion: 4, IdempotencyKey: "retry-once"}
	if err := validateRequest(request); err != nil {
		t.Fatalf("project setup retry command rejected: %v", err)
	}
	request.ExpectedVersion = 0
	if err := validateRequest(request); err == nil {
		t.Fatal("unversioned project setup retry accepted")
	}
}

type deadlineDispatcher struct{}

func (deadlineDispatcher) Handle(ctx context.Context, _ Request) (Response, error) {
	<-ctx.Done()
	return Response{}, ctx.Err()
}

func TestLocalSocketReturnsSupervisorDeadlineError(t *testing.T) {
	base, err := os.MkdirTemp("/tmp", "ww-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	path := filepath.Join(base, "control", ipcFixtureSocketFile)
	server, err := Listen(path, deadlineDispatcher{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	_, err = NewClient(path).Call(ctx, Request{RequestID: "approval-deadline", Operation: "plan.review", PlanID: "fixture", ContentHash: "inspected", ExpectedVersion: 1, IdempotencyKey: "approval", Payload: []byte(`{"action":"approve"}`)})
	if err == nil || err.Error() != context.DeadlineExceeded.Error() {
		t.Fatalf("approval timeout = %v, want %v", err, context.DeadlineExceeded)
	}
}
