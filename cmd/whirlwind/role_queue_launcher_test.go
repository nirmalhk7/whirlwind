package main

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"whirlwind/internal/control"
	"whirlwind/internal/model"
)

func TestRoleQueueHTTPThroughLauncher(t *testing.T) {
	if os.Getenv("WHIRLWIND_TEST_SEEDED_PTY") != "1" {
		t.Skip("set WHIRLWIND_TEST_SEEDED_PTY=1 for the shipped-launcher socket test")
	}
	repo := t.TempDir()
	repoPolicy, hash := seedTerminalRepository(t, repo)
	project := model.Project{ID: "fixture-project", Name: "Queue Fixture", Path: repo, Policy: repoPolicy, PolicyHash: hash}
	state, _ := startStoppedTestLauncher(t, "version: 1\nworkers: {stopped: true}\nproviders: []\nagents: {}\n")
	commandPath := control.SocketPath(state)
	assertPrivateLauncherSocket(t, commandPath)
	queuePath := strings.TrimSuffix(commandPath, ".sock") + "-queues.sock"
	assertPrivateLauncherSocket(t, queuePath)
	assertLauncherQueueHTTP(t, queuePath)
	assertLauncherCommands(t, state, commandPath, project)
}

func startStoppedTestLauncher(t *testing.T, configuration string) (state, home string) {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	goEnv, err := exec.CommandContext(t.Context(), "go", "env", "-json", "GOCACHE", "GOMODCACHE", "GOTOOLCHAIN").Output()
	if err != nil {
		t.Fatalf("read Go environment: %v", err)
	}
	var caches struct{ GOCACHE, GOMODCACHE, GOTOOLCHAIN string }
	if err := json.Unmarshal(goEnv, &caches); err != nil {
		t.Fatal(err)
	}
	state, home = t.TempDir(), t.TempDir()
	settings := filepath.Join(state, "settings.yaml")
	if err := os.WriteFile(settings, []byte(configuration), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(action string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, filepath.Join(root, "bin", "whirlwind"), action)
		cmd.Dir = root
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home,
			"WHIRLWIND_ROOT=" + root, "WHIRLWIND_DATA_DIR=" + state, "WHIRLWIND_SETTINGS_FILE=" + settings,
			"GOCACHE=" + caches.GOCACHE, "GOMODCACHE=" + caches.GOMODCACHE, "GOTOOLCHAIN=" + caches.GOTOOLCHAIN, "GOPROXY=off"}
		if detail, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("launcher %s: %v: %s", action, err, detail)
		}
	}
	run("start")
	t.Cleanup(func() { run("stop") })
	run("status")
	return state, home
}

func assertPrivateLauncherSocket(t *testing.T, path string) {
	t.Helper()
	dir, err := os.Lstat(filepath.Dir(path))
	if err != nil || !dir.IsDir() || dir.Mode().Perm() != 0700 {
		t.Fatalf("listener directory %s is missing or not private: %v, %v", path, dir, err)
	}
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSocket == 0 || info.Mode().Perm() != 0600 {
		t.Fatalf("listener %s is missing or not private: %v, %v", path, info, err)
	}
}

func assertLauncherQueueHTTP(t *testing.T, path string) {
	t.Helper()
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", path)
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Timeout: 6 * time.Second, Transport: transport}
	for _, tc := range []struct {
		path, body, status string
		code               int
	}{
		{"/api/v1/queues/planner_tasks/push", "{}", "queued", http.StatusOK},
		{"/api/v1/queues/planner_tasks/pop", "{}", "waiting", http.StatusOK},
		{"/api/v1/queues/planner_tasks/push", `{"plan_id":"missing","version":1}`, "", http.StatusConflict},
		{"/api/v1/queues/planner_tasks/ack", "{}", "", http.StatusNotFound},
		{"/api/v1/projects", "{}", "", http.StatusNotFound},
		{"/webhooks/github", "{}", "", http.StatusNotFound},
	} {
		resp, err := client.Post("http://localhost"+tc.path, "application/json", strings.NewReader(tc.body))
		if err != nil {
			t.Fatal(err)
		}
		var body control.RoleQueueAdmission
		if tc.status != "" {
			err = json.NewDecoder(resp.Body).Decode(&body)
		}
		_ = resp.Body.Close()
		if err != nil || resp.StatusCode != tc.code || body.Status != tc.status {
			t.Fatalf("%s got status %d and body %+v: %v", tc.path, resp.StatusCode, body, err)
		}
	}
}

func assertLauncherCommands(t *testing.T, state, path string, project model.Project) {
	t.Helper()
	ctx := t.Context()
	response := callLauncherCommand(t, path, control.Request{RequestID: "events-1", Operation: "inspect.events", Limit: 20})
	if response.Error != "" || response.RequestID != "events-1" {
		t.Fatalf("inspect.events did not return a correlated success: %+v", response)
	}
	if response.Result != nil {
		if events, ok := response.Result.([]any); !ok || len(events) > 20 {
			t.Fatalf("expected up to 20 events, got %+v", response.Result)
		}
	}

	// Seed a selected Planner revision for a real checkout. Workers stay
	// stopped and the fixture has no provider.
	s := openSeededTerminalStore(t, state)
	if err := s.Put(ctx, "projects", project.ID, project, 0); err != nil {
		t.Fatal(err)
	}
	plan := model.ExecutionPlan{
		ID: "fixture-plan", ProjectID: project.ID, Stage: "planning",
		Selection: &model.SelectionAuthorization{CandidateID: "fixture-idea", SelectedAt: "2026-01-01T00:00:00Z"},
	}
	if err := s.Put(ctx, "execution_plans", plan.ID, plan, 0); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id, operation, want string
		version             int
	}{
		{"push-current", control.RoleQueuePushOperation, "queued", 1},
		{"pop-stopped", control.RoleQueuePopOperation, "waiting", 1},
		{"push-stale", control.RoleQueuePushOperation, "", 2},
		{"legacy-route", "/api/v1/projects", "", 1},
	} {
		response := callLauncherCommand(t, path, control.Request{
			RequestID: tc.id, Operation: tc.operation, IdempotencyKey: tc.id,
			ProjectID: plan.ProjectID, PlanID: plan.ID, ExpectedVersion: tc.version,
			Payload: json.RawMessage(`{"queue":"planner_tasks"}`),
		})
		result, _ := response.Result.(map[string]any)
		if response.RequestID != tc.id || (response.Error == "") != (tc.want != "") || (tc.want != "" && result["status"] != tc.want) {
			t.Errorf("%s: response %+v, want %q", tc.id, response, tc.want)
		}
	}
}

func callLauncherCommand(t *testing.T, path string, request control.Request) control.Response {
	t.Helper()
	conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetDeadline(time.Now().Add(15 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := json.NewEncoder(conn).Encode(request); err != nil {
		t.Fatal(err)
	}
	if err := conn.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		t.Fatal(err)
	}
	var response control.Response
	if err := json.Unmarshal(line, &response); err != nil {
		t.Fatal(err)
	}
	return response
}
