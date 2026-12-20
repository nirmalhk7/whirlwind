package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"whirlwind/internal/model"
	"whirlwind/internal/settingsfile"
	"whirlwind/internal/store"
	"whirlwind/internal/workflow"
)

const liveSettingsOn = `version: 1
workers: {stopped: false, disk_stop_gib: 1, disk_resume_gib: 2}
providers: [{id: fixture, name: Fixture, kind: acp, command: [/usr/bin/true], capabilities: [plan]}]
agents: {plan: [{provider: fixture, model: before-edit}]}
`

func TestRunningEngineAppliesSelectedSettingsAndReportsInvalidEdits(t *testing.T) {
	ctx := store.WithoutSettingsSource(t.Context())
	data := t.TempDir()
	settings := filepath.Join(t.TempDir(), "operator.yaml")
	replaceLiveSettings(t, settings, liveSettingsOn)
	replaceLiveSettings(t, filepath.Join(data, "settings.yaml"), "not the launcher-selected settings")
	db, err := store.Open(filepath.Join(data, "index.db"))
	mustSeedTerminal(t, err)
	defer db.Close()
	mustSeedTerminal(t, settingsfile.Attach(t.Context(), db, settings))
	before, err := db.Get(ctx, "settings", "global")
	mustSeedTerminal(t, err)
	for id, stage := range map[string]string{"ready": "plan_approval", "manual": "paused"} {
		mustSeedTerminal(t, db.Put(ctx, "execution_plans", id, model.ExecutionPlan{
			ID: id, Stage: stage, Selection: &model.SelectionAuthorization{CandidateID: "fixture", SelectedAt: "2026-12-19T01:00:00Z"},
		}, 0))
	}
	engine := workflow.New(db, nil, data)
	run, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); engine.Run(run) }()
	defer func() { cancel(); <-done }()
	waitLiveSettings(t, engine.DispatchHealth, func(h model.DispatchHealth) bool { return h.Checked && h.BlockReason == "" })

	invalid := liveSettingsOn + "unknown_setting: true\n"
	replaceLiveSettings(t, settings, invalid)
	waitLiveSettings(t, engine.DispatchHealth, func(h model.DispatchHealth) bool {
		return strings.Contains(h.BlockReason, "unknown_setting") && strings.Contains(h.BlockReason, settings)
	})
	after, err := db.Get(ctx, "settings", "global")
	mustSeedTerminal(t, err)
	if after.Version != before.Version || string(after.Data) != string(before.Data) {
		t.Fatalf("invalid settings changed accepted settings: before=%s after=%s", before.Data, after.Data)
	}
	if err := engine.Step(t.Context(), "ready"); err == nil || !strings.Contains(err.Error(), "unknown_setting") {
		t.Fatalf("direct work admission did not reject invalid settings: %v", err)
	}
	assertLivePlanStage(t, db, ctx, "ready", "plan_approval", "")
	mustSeedTerminal(t, db.Put(ctx, "operations", "active-ideation", model.Operation{
		Kind: "ideation", Subject: "fixture", Stage: "running", Input: map[string]string{"trigger": "cron"},
	}, 0))

	stopped := strings.Replace(liveSettingsOn, "stopped: false", "stopped: true", 1)
	replaceLiveSettings(t, settings, stopped)
	waitLiveSettings(t, engine.DispatchHealth, func(h model.DispatchHealth) bool { return h.Checked && h.BlockReason == "" })
	assertLivePlanStage(t, db, ctx, "ready", "paused", model.GlobalRunnerStopReason)
	assertLivePlanStage(t, db, ctx, "manual", "paused", "")
	assertLiveIdeationStage(t, db, ctx, "paused", model.GlobalRunnerStopReason)
	if err := engine.Step(t.Context(), "ready"); err != nil {
		t.Fatalf("stepping a paused plan must be a no-op: %v", err)
	}
	// A ready item inserted after the global pause must still be refused.
	mustSeedTerminal(t, db.Put(ctx, "execution_plans", "pending", model.ExecutionPlan{
		ID: "pending", Stage: "planning",
	}, 0))
	if err := engine.Step(t.Context(), "pending"); !errors.Is(err, workflow.ErrRunnersStopped) {
		t.Fatalf("direct work admission allowed stopped runners: %v", err)
	}

	resume := strings.NewReplacer("disk_stop_gib:", "project_slots: 3, disk_stop_gib:", "before-edit", "after-edit").Replace(liveSettingsOn)
	replaceLiveSettings(t, settings, resume)
	waitLiveSettings(t, func() workflow.Settings {
		record, err := db.Get(ctx, "settings", "global")
		mustSeedTerminal(t, err)
		workers, err := store.Decode[workflow.Settings](record)
		mustSeedTerminal(t, err)
		return workers
	}, func(s workflow.Settings) bool { return s.ProjectSlots == 3 && !s.Stopped })
	assertLivePlanStage(t, db, ctx, "ready", "plan_approval", "")
	assertLivePlanStage(t, db, ctx, "manual", "paused", "")
	assertLiveIdeationStage(t, db, ctx, "queued", "")
	record, err := db.Get(ctx, "agents", "plan")
	mustSeedTerminal(t, err)
	queue, err := store.Decode[model.AgentConfig](record)
	mustSeedTerminal(t, err)
	if len(queue.Chain) != 1 || queue.Chain[0].Model != "after-edit" {
		t.Fatalf("updated planner model was not applied to the live engine: %+v", queue)
	}
	written, err := os.ReadFile(settings)
	mustSeedTerminal(t, err)
	if string(written) != resume {
		t.Fatalf("supervisor rewrote the operator's YAML: %s", written)
	}
}

func waitLiveSettings[T any](t *testing.T, read func() T, ready func(T) bool) {
	t.Helper()
	deadline := time.Now().Add(6 * time.Second)
	for {
		got := read()
		if ready(got) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("live settings transition did not settle: %+v", got)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func replaceLiveSettings(t *testing.T, path, content string) {
	t.Helper()
	replacement := path + ".next"
	mustSeedTerminal(t, os.WriteFile(replacement, []byte(content), 0600))
	mustSeedTerminal(t, os.Rename(replacement, path))
}

func assertLivePlanStage(t *testing.T, db *store.Store, ctx context.Context, id, stage, reason string) {
	t.Helper()
	record, err := db.Get(ctx, "execution_plans", id)
	mustSeedTerminal(t, err)
	plan, err := store.Decode[model.ExecutionPlan](record)
	mustSeedTerminal(t, err)
	if plan.Stage != stage || plan.Error != reason {
		t.Fatalf("plan %s = %s (%s), want %s (%s)", id, plan.Stage, plan.Error, stage, reason)
	}
}

func assertLiveIdeationStage(t *testing.T, db *store.Store, ctx context.Context, stage, reason string) {
	t.Helper()
	record, err := db.Get(ctx, "operations", "active-ideation")
	mustSeedTerminal(t, err)
	operation, err := store.Decode[model.Operation](record)
	mustSeedTerminal(t, err)
	if operation.Stage != stage || operation.Error != reason {
		t.Fatalf("ideation = %s (%s), want %s (%s)", operation.Stage, operation.Error, stage, reason)
	}
}
