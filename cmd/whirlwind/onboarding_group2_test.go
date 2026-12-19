package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

func (f onboardingFixture) verifyIdeation(t *testing.T, project model.Project, chosen string) {
	t.Helper()
	runID := scheduledOnboardingRun(t, f, project)
	waitOnboardingOperation(t, f, runID)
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
		result.Purpose != "generation" || result.Summary != onboardingReply(onboardingRepositoryRevision(t, f.repo)) {
		t.Fatalf("final generation reply or session lost: %+v, %v", result, err)
	}
}

func scheduledOnboardingRun(t *testing.T, f onboardingFixture, project model.Project) string {
	t.Helper()
	// This fixture has already initialized the project tools and saved policy.
	// Record setup readiness without requiring real analyzer binaries.
	record, err := f.server.Store.Get(f.ctx, "projects", project.ID)
	if err != nil {
		t.Fatal(err)
	}
	project.Status = "approved"
	if err := f.server.Store.Put(f.ctx, "projects", project.ID, project, record.Version); err != nil {
		t.Fatal(err)
	}
	f.server.Engine.Daily(f.ctx)
	rows, err := f.server.Store.List(f.ctx, "operations")
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		op, err := store.Decode[model.Operation](row)
		if err != nil {
			t.Fatal(err)
		}
		if op.Kind == "ideation" && op.Subject == project.ID {
			return row.ID
		}
	}
	t.Fatal("eligible fixture project had no scheduled run")
	return ""
}

func waitOnboardingOperation(t *testing.T, f onboardingFixture, id string) {
	t.Helper()
	startup, cancelStartup := context.WithTimeout(f.ctx, time.Minute)
	defer cancelStartup()
	ctx := startup
	phase := "waiting for ACP session readiness"
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		record, err := f.server.Store.Get(ctx, "operations", id)
		if err != nil {
			t.Fatalf("onboarding ideation %s (%s): read operation: %v", id, phase, err)
		}
		var operation struct{ Stage, Error string }
		if err := json.Unmarshal(record.Data, &operation); err != nil {
			t.Fatal(err)
		}
		if operation.Stage == "complete" {
			return
		}
		if operation.Stage == "failed" {
			t.Fatalf("onboarding ideation %s (%s): %s", id, phase, operation.Error)
		}
		if ctx == startup && onboardingSessionReady(t, ctx, f.server.Store, id) {
			var cancelCompletion context.CancelFunc
			ctx, cancelCompletion = context.WithTimeout(f.ctx, 30*time.Second)
			defer cancelCompletion()
			cancelStartup()
			phase = "waiting for ideation completion after ACP session readiness"
		}
		select {
		case <-ctx.Done():
			t.Fatalf("onboarding ideation %s (%s): %v", id, phase, ctx.Err())
		case <-ticker.C:
		}
	}
}

func onboardingSessionReady(t *testing.T, ctx context.Context, s *store.Store, id string) bool {
	t.Helper()
	records, err := s.List(ctx, "sessions")
	if err != nil {
		t.Fatalf("onboarding ideation %s: read ACP readiness: %v", id, err)
	}
	for _, record := range records {
		attempt, err := store.Decode[model.Attempt](record)
		if err != nil {
			t.Fatalf("onboarding ideation %s: decode ACP readiness: %v", id, err)
		}
		if attempt.OperationID == id && attempt.SessionID == onboardingSessionID {
			return true
		}
	}
	return false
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
