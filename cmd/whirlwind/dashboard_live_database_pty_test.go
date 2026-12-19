package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"whirlwind/internal/model"
	"whirlwind/internal/workflow"
)

func TestDashboardReadsCommittedSQLiteChangesWhileOpenThroughPTY(t *testing.T) {
	if os.Getenv("WHIRLWIND_TEST_SEEDED_PTY") != "1" {
		t.Skip("set WHIRLWIND_TEST_SEEDED_PTY=1 for SQLite-backed terminal acceptance")
	}
	data := t.TempDir()
	db := openSeededTerminalStore(t, data)
	engine := workflow.New(db, nil, data)
	engine.PlansRoot = filepath.Join(data, "plans")
	seedTerminalWorkflow(t, db, engine, data)
	mustSeedTerminal(t, db.Put(t.Context(), "verification", "large-existing-log", map[string]string{
		"output": strings.Repeat("saved check log\n", 42_000),
	}, 0))
	python, err := exec.LookPath("python3")
	mustSeedTerminal(t, err)
	output, err := exec.Command(python, "../../scripts/dashboard-seeded-pty.py", data, "live-database").CombinedOutput()
	if err != nil {
		t.Fatalf("live SQLite terminal failed: %v\n%s", err, output)
	}
	t.Log(string(output))
	plan := terminalFixtureRecord[model.ExecutionPlan](t, db, "execution_plans", "reviewing-plan", 2)
	if plan.Stage != "repair" {
		t.Fatalf("dashboard changed the persisted stage: %s", plan.Stage)
	}
}
