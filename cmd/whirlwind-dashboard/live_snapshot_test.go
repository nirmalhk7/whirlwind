package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"whirlwind/internal/control"
	"whirlwind/internal/model"
)

func TestOfflineDashboardReadsLargeSavedRowsAndSubsequentChanges(t *testing.T) {
	data, db := openDashboardFixture(t)
	ctx := t.Context()
	const id = "live-record"
	old := strings.Repeat("saved output\n", 50_000)
	if err := db.Put(ctx, "verification", id, map[string]string{"output": old}, 0); err != nil {
		t.Fatal(err)
	}
	for i, output := range []string{old, "new output"} {
		if i > 0 {
			if err := db.Put(ctx, "verification", id, map[string]string{"output": output}, i); err != nil {
				t.Fatal(err)
			}
		}
		snapshot, err := loadSnapshot(ctx, data)
		if err != nil {
			t.Fatal(err)
		}
		records := snapshot["verification"]
		if len(records) != 1 || records[0].Version != i+1 {
			t.Fatalf("wrong snapshot rows or version: got %d rows; want version %d", len(records), i+1)
		}
		var got map[string]string
		if err := json.Unmarshal(records[0].Data, &got); err != nil || got["output"] != output {
			t.Fatal("read-only snapshot omitted or changed committed output")
		}
	}
}

func TestDashboardTransportErrorsAllowFallbackButProtocolErrorsDoNot(t *testing.T) {
	for _, err := range []error{io.EOF, io.ErrUnexpectedEOF, &net.OpError{Op: "read", Err: syscall.ECONNRESET}} {
		if !supervisorTransportLost(fmt.Errorf("inspect record: %w", err)) {
			t.Errorf("transport error was not recognized: %v", err)
		}
	}
	if supervisorTransportLost(errors.New("inspection cursor did not advance")) {
		t.Fatal("a protocol error silently became read-only mode")
	}
}

func TestDashboardDropsPartialSocketReadThenRejoinsSupervisor(t *testing.T) {
	data, db := openDashboardFixture(t)
	ctx := t.Context()
	const id = "saved"
	if err := db.Put(ctx, "projects", id, model.Project{ID: id, Name: "durable"}, 0); err != nil {
		t.Fatal(err)
	}
	path := control.SocketPath(data)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", path)
	if errors.Is(err, syscall.EPERM) {
		t.Skipf("Unix sockets unavailable: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	if err := listener.(*net.UnixListener).SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() {
		served <- serveInterruptedDashboardPoll(listener)
	}()
	offline, err := loadSnapshot(ctx, data)
	if err != nil {
		t.Fatal(err)
	}
	if err := <-served; err != nil {
		t.Fatal(err)
	}
	assertSnapshotSource(t, offline, id, "durable", false)
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	startDashboardFixtureServer(t, data, control.SupervisorDispatcher{DB: db.DB})
	if err := db.Put(ctx, "projects", id, model.Project{ID: id, Name: "after reconnect"}, 1); err != nil {
		t.Fatal(err)
	}
	online, err := loadSnapshot(ctx, data)
	if err != nil {
		t.Fatal(err)
	}
	assertSnapshotSource(t, online, id, "after reconnect", true)
}

func serveInterruptedDashboardPoll(listener net.Listener) error {
	first, err := listener.Accept()
	if err != nil {
		return err
	}
	defer first.Close()
	var req control.Request
	if err := json.NewDecoder(first).Decode(&req); err != nil {
		return err
	}
	if err := json.NewEncoder(first).Encode(control.Response{
		RequestID: req.RequestID,
		Result: control.RecordPage{Kind: "projects", NextCursor: 1, Records: []model.Record{
			{ID: "partial", CreatedOrder: 1, Data: json.RawMessage(`{"id":"partial"}`)},
		}},
	}); err != nil {
		return err
	}
	next, err := listener.Accept()
	if err != nil {
		return err
	}
	return next.Close()
}

func assertSnapshotSource(t *testing.T, snapshot control.Snapshot, id, name string, online bool) {
	t.Helper()
	records := snapshot["projects"]
	if len(records) != 1 || records[0].ID != id || !strings.Contains(string(records[0].Data), name) {
		t.Fatalf("expected durable project %q (%s), got %v", id, name, records)
	}
	if status := string(snapshot["supervisor"][0].Data); status != fmt.Sprintf(`{"online":%t}`, online) {
		t.Fatalf("online=%t, status=%s", online, status)
	}
}
