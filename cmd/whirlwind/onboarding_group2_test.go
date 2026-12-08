package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
	"whirlwind/internal/workflow"
)

func (f onboardingFixture) verifyIdeation(t *testing.T, project model.Project, chosen string) {
	t.Helper()
	f.enableIdeationCron(t)
	f.server.Engine.Daily(f.ctx)
	runs, err := f.server.Store.List(f.ctx, "operations")
	if err != nil {
		t.Fatal(err)
	}
	var complete bool
	for _, record := range runs {
		op, err := store.Decode[model.Operation](record)
		if err != nil {
			t.Fatal(err)
		}
		if op.Kind == "ideation" && op.Subject == project.ID {
			if op.Stage != "complete" {
				t.Fatalf("cron ideation ended in %s: %s", op.Stage, op.Error)
			}
			complete = true
		}
	}
	if !complete {
		records, err := f.server.Store.List(f.ctx, "schedules")
		if err != nil {
			t.Fatal(err)
		}
		for _, record := range records {
			t.Logf("schedule %s: %s", record.ID, record.Data)
		}
		t.Fatalf("cron wrote no completed ideation run for project %s (setup %q)", project.ID, project.Status)
	}
	var directions []model.Record
	if err := json.Unmarshal(f.request(t, "GET", "/directions", nil, 200), &directions); err != nil || len(directions) != 4 {
		t.Fatalf("agent reply not applied: %d directions, %v", len(directions), err)
	}
	var sessions []model.Record
	if err := json.Unmarshal(f.request(t, "GET", "/sessions", nil, 200), &sessions); err != nil || len(sessions) != 1 {
		t.Fatalf("expected one saved generation session: %d sessions, %v", len(sessions), err)
	}
	var result struct {
		Purpose   string `json:"purpose"`
		Provider  string `json:"provider"`
		SessionID string `json:"session_id"`
		Summary   string `json:"summary"`
		Finished  bool   `json:"finished"`
	}
	if err := json.Unmarshal(sessions[0].Data, &result); err != nil || result.Provider != chosen || result.SessionID != onboardingSessionID || !result.Finished ||
		result.Purpose != "generation" || result.Summary != onboardingReply {
		t.Fatalf("final generation reply or session lost: %+v, %v", result, err)
	}
}

func (f onboardingFixture) enableIdeationCron(t *testing.T) {
	t.Helper()
	record, err := f.server.Store.Get(f.ctx, "settings", "global")
	if err != nil && err != store.ErrNotFound {
		t.Fatal(err)
	}
	settings := workflow.DefaultSettings()
	if err == nil {
		mustSeedTerminal(t, json.Unmarshal(record.Data, &settings))
	}
	settings.Ideation.Cron = "CRON_TZ=UTC * * * * *"
	if err := f.server.Store.Put(f.ctx, "settings", "global", settings, record.Version); err != nil {
		t.Fatal(err)
	}

}

func TestGoOnboardingRejectsInvalidSetup(t *testing.T) {
	f := newOnboardingFixture(t, "codex")
	f.request(t, "POST", onboardingProvidersPath, model.Provider{ID: "invalid", Name: "Invalid", Kind: "codex", Command: []string{"codex"}}, 422)
	f.request(t, "POST", onboardingProvidersPath, model.Provider{ID: "empty", Name: "Empty", Kind: "acp"}, 422)
	var missing model.Record
	if err := json.Unmarshal(f.request(t, "POST", onboardingProvidersPath, model.Provider{ID: "missing", Name: "Missing", Kind: "acp", Command: []string{filepath.Join(t.TempDir(), "missing-agent")}}, 201), &missing); err != nil {
		t.Fatal(err)
	}
	p, err := store.Decode[model.Provider](missing)
	if err != nil || p.Available {
		t.Fatalf("missing executable marked available: %+v, %v", p, err)
	}
	policyPath := filepath.Join(f.repo, onboardingPolicyYAML)
	committed, err := os.ReadFile(policyPath)
	if err != nil {
		t.Fatal(err)
	}
	writeFixtureFile(t, policyPath, string(committed)+"# uncommitted\n", 0600)
	f.request(t, "POST", onboardingProjectsPath, map[string]string{"name": "Uncommitted", "path": f.repo}, 422)
	if err := os.Remove(policyPath); err != nil {
		t.Fatal(err)
	}
	f.request(t, "POST", onboardingProjectsPath, map[string]string{"name": "Missing policy", "path": f.repo}, 422)
}
