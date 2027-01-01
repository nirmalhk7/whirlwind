package main

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"

	"whirlwind/internal/control"
	"whirlwind/internal/model"
)

func TestRecoveryInspectionThroughLauncher(t *testing.T) {
	if os.Getenv("WHIRLWIND_TEST_SEEDED_PTY") != "1" {
		t.Skip("set WHIRLWIND_TEST_SEEDED_PTY=1 to test the shipped launcher")
	}
	ctx := t.Context()
	data := t.TempDir()
	buildCache, err := exec.Command("go", "env", "GOCACHE").Output()
	mustSeedTerminal(t, err)
	moduleCache, err := exec.Command("go", "env", "GOMODCACHE").Output()
	mustSeedTerminal(t, err)
	db := openSeededTerminalStore(t, data)
	const id, project = "plan_3b34b267-cd66-58c4-81fc-9d8db85c31fb", "recovery-project"
	mustSeedTerminal(t, db.Put(ctx, "projects", project, model.Project{ID: project, Name: "Recovery Fixture"}, 0))
	task := model.ExecutionPlan{
		ID: id, ProjectID: project, PlanVersion: 2, Stage: "waiting_quota",
		Branch: "codex/whirlwind-" + id + "-v2", Worktree: "/fixture/worktrees/" + id + "/v2/shared",
		Budget: &model.BudgetPolicy{MaxTokens: 1000, MaxCost: 10, AttemptTokens: 100, AttemptCost: 3},
		Wait: &model.ExecutionPlanWait{
			Kind: "quota", Reason: "Fixture provider quota exhausted",
			PlanVersion: 2, NextCheckAt: "2099-01-01T00:00:00Z",
		},
	}
	mustSeedTerminal(t, db.Put(ctx, "execution_plans", id, task, 0))
	// Exercise the legacy read path with a plan predating stored CRC32 tags.
	_, err = db.DB.Exec("UPDATE resources SET data=json_set(data,'$.idea_id','idea_1e2feb89414c343c') WHERE kind='execution_plans' AND id=?", id)
	mustSeedTerminal(t, err)
	tokens, cost := int64(125), 2.0
	usage := model.UsageEntry{
		AttemptID: "known", TaskID: id, Delta: &model.Usage{TotalTokens: &tokens, Cost: &cost},
	}
	mustSeedTerminal(t, db.Put(ctx, "usage", "known", usage, 0))
	reservation := model.BudgetReservation{AttemptID: "interrupted", TaskID: id, Status: "uncertain", Tokens: 100, Cost: 3}
	mustSeedTerminal(t, db.Put(ctx, "budget_reservations", "interrupted", reservation, 0))
	dispatcher := control.SupervisorDispatcher{DB: db.DB}
	before, err := dispatcher.Snapshot(ctx, 100)
	mustSeedTerminal(t, err)
	beforeUsage, err := db.TaskUsage(ctx, id)
	mustSeedTerminal(t, err)
	response, err := dispatcher.Handle(ctx, control.Request{Operation: control.TaskRecoveryOperation, PlanID: id})
	mustSeedTerminal(t, err)

	root, err := filepath.Abs("../..")
	mustSeedTerminal(t, err)
	home := filepath.Join(data, "home")
	mustSeedTerminal(t, os.Mkdir(home, 0700))
	run := func(t *testing.T, command string, args ...string) []byte {
		t.Helper()
		cmd := exec.CommandContext(ctx, command, args...)
		cmd.Dir = root
		cmd.Env = []string{
			"PATH=" + os.Getenv("PATH"), "HOME=" + home, "GOMODCACHE=" + strings.TrimSpace(string(moduleCache)), "WHIRLWIND_ROOT=" + root,
			"GOCACHE=" + strings.TrimSpace(string(buildCache)),
			"WHIRLWIND_DATA_DIR=" + data, "TERM=xterm-256color", "PYTHONDONTWRITEBYTECODE=1",
			"GOTOOLCHAIN=local", "GOPROXY=off", "GOSUMDB=off",
		}
		for _, key := range []string{"GOCACHE", "GOMODCACHE", "GOFLAGS"} {
			if value := os.Getenv(key); value != "" {
				cmd.Env = append(cmd.Env, key+"="+value)
			}
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s %v: %v\n%s", command, args, err, out)
		}
		return out
	}

	recovery, ok := response.Result.(model.TaskRecovery)
	if !ok {
		t.Fatalf("wrong inspection response: %+v", response)
	}
	if recovery.PlanID != id || recovery.RecordVersion != 1 || recovery.PlanVersion != 2 ||
		recovery.Blocker != task.Wait.Reason || recovery.NextCheckAt != task.Wait.NextCheckAt ||
		recovery.NextAction != "Wait for the supervisor to recheck provider capacity." {
		t.Fatalf("incorrect recovery decision: %+v", recovery)
	}
	budget := recovery.Budget
	if budget.KnownTokens != 125 || budget.KnownCost != 2 ||
		budget.ReservedTokens != 100 || budget.ReservedCost != 3 ||
		budget.UnknownTokenAttempts != 1 || budget.UnknownCostAttempts != 1 ||
		budget.UncertainReservations != 1 || budget.RemainingTokens != nil || budget.RemainingCost != nil {
		t.Fatalf("incorrect uncertain budget: %+v", budget)
	}

	python, err := exec.LookPath("python3")
	mustSeedTerminal(t, err)
	runDashboard := func(t *testing.T) {
		t.Helper()
		run(t, python, "-c", `import os
import sys
sys.path.insert(0, "scripts")
from dashboard_pty_support import PTYSession

session = PTYSession(os.environ.copy())
try:
    session.wait_for_render("Recovery Fixture", "Inbox")
    os.write(session.master, b"\t\t\tt")
    session.wait_for_render("Enter to inspect")
    os.write(session.master, b"\r")
    session.wait_for_render("0cb844d7", "Fixture provider quota exhausted", "Uncertain reservations: 1", "unknown (limit 1000)", "Wait for the supervisor to recheck provider capacity.")
    assert "plan_3b34b267" not in session.screen_text()
finally:
    session.close()
`)
	}
	t.Run("offline_dashboard", func(t *testing.T) { runDashboard(t) })
	t.Run("online", func(t *testing.T) {
		server, err := control.Listen(control.SocketPath(data), dispatcher)
		if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) {
			t.Skipf("Unix socket unavailable: %v", err)
		}
		mustSeedTerminal(t, err)
		defer func() { _ = server.Close() }()
		var cli model.TaskRecovery
		mustSeedTerminal(t, json.Unmarshal(run(t, "./bin/whirlwind", "inspect", "0CB844D7"), &cli))
		want := recovery
		want.PlanID = "0cb844d7"
		if cli.IdeaCRC32 != "0cb844d7" || !reflect.DeepEqual(want, cli) {
			t.Fatalf("CLI differs from saved inspection: %+v", cli)
		}
		runDashboard(t)
	})

	after, err := dispatcher.Snapshot(ctx, 100)
	mustSeedTerminal(t, err)
	afterUsage, err := db.TaskUsage(ctx, id)
	mustSeedTerminal(t, err)
	if !reflect.DeepEqual(before, after) || !reflect.DeepEqual(beforeUsage, afterUsage) {
		t.Fatal("inspection mutated the saved workflow or usage")
	}
}
