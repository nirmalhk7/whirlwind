package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"whirlwind/internal/model"
)

const historicalFixture = "testdata/compatibility/unversioned-parity-v1"

func TestSchemaCompatibilityUpgradeAndRollback(t *testing.T) {
	snapshot := filepath.Join(t.TempDir(), "whirlwind.db")
	createCompatibilityDB(t, snapshot, fixtureSQL(t, "schema.sql")+fixtureSQL(t, "records.sql"))
	original := readCompatibilityFile(t, snapshot)

	// Both copies start with the same closed fixture. Rollback never opens
	// the candidate's database or copies its post-upgrade writes.
	rollback := writeCompatibilityCopy(t, original)
	candidate := writeCompatibilityCopy(t, original)

	reader := openCompatibilityStore(t, OpenReadOnly, candidate)
	assertSchemaVersion(t, reader, 0)
	assertCompatibilityRecords(t, reader)
	closeCompatibilityStore(t, reader)
	assertCompatibilityFile(t, candidate, original)

	upgraded := openCompatibilityStore(t, Open, candidate)
	assertSchemaVersion(t, upgraded, 1)
	assertCompatibilityRecords(t, upgraded)
	ctx := context.Background()
	if err := upgraded.Put(ctx, "execution_plans", "fixture-plan", model.ExecutionPlan{}, 3); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale resource version accepted: %v", err)
	}
	if err := upgraded.Remember(ctx, "candidate-only", "request", 202, []byte("{}")); err != nil {
		t.Fatal(err)
	}
	closeCompatibilityStore(t, upgraded)

	upgraded = openCompatibilityStore(t, Open, candidate)
	assertSchemaVersion(t, upgraded, 1)
	assertCompatibilityRecords(t, upgraded)
	assertCompatibilityReceipt(t, upgraded, "candidate-only", "request", 202, "{}")
	closeCompatibilityStore(t, upgraded)

	restored := openCompatibilityStore(t, OpenReadOnly, rollback)
	assertSchemaVersion(t, restored, 0)
	assertCompatibilityRecords(t, restored)
	assertCompatibilityReceipt(t, restored, "candidate-only", "request", 0, "")
	closeCompatibilityStore(t, restored)
	assertCompatibilityFile(t, rollback, original)
	assertCompatibilityFile(t, snapshot, original)
}

func TestSchemaCompatibilityRefusesUnsupportedState(t *testing.T) {
	historical := fixtureSQL(t, "schema.sql") + fixtureSQL(t, "records.sql")
	for _, tc := range []struct{ name, seed string }{
		{"obsolete layout", "CREATE TABLE execution_plans(id TEXT); INSERT INTO execution_plans VALUES('fixture-plan');"},
		{"unrelated database", "CREATE TABLE unrelated(id TEXT); INSERT INTO unrelated VALUES('fixture-row');"},
		{"unknown core layout", historical + "PRAGMA user_version=1; ALTER TABLE ideas ADD COLUMN obsolete_metadata TEXT;"},
		{"future version", historical + "PRAGMA user_version=2;"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "whirlwind.db")
			createCompatibilityDB(t, path, tc.seed)
			original := readCompatibilityFile(t, path)
			for _, open := range []func(string) (*Store, error){OpenReadOnly, Open} {
				s, err := open(path)
				if s != nil {
					_ = s.Close()
				}
				if s != nil || !errors.Is(err, errUnsupportedSchema) {
					t.Fatalf("unsupported state opened: %v", err)
				}
				assertCompatibilityFile(t, path, original)
				for _, suffix := range []string{"-wal", "-shm", "-journal"} {
					if _, err := os.Stat(path + suffix); !errors.Is(err, os.ErrNotExist) {
						t.Errorf("refusal left %s sidecar: %v", suffix, err)
					}
				}
			}
		})
	}
}

func TestSchemaCompatibilityRefusesUnsupportedWAL(t *testing.T) {
	source := filepath.Join(t.TempDir(), "source.db")
	createCompatibilityDB(t, source, fixtureSQL(t, "schema.sql"))
	db, err := sql.Open("sqlite", source)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec(`PRAGMA journal_mode=WAL;
		PRAGMA user_version=99;
		INSERT INTO idempotency VALUES ('wal-only','fixture',202,x'7b7d');`); err != nil {
		t.Fatal(err)
	}

	// Model a stopped database with committed frames still in the WAL.
	// The only connection stays idle while its two durable files are copied.
	mainBytes := readCompatibilityFile(t, source)
	walBytes := readCompatibilityFile(t, source+"-wal")
	path := writeCompatibilityCopy(t, mainBytes)
	if err := os.WriteFile(path+"-wal", walBytes, 0600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if s != nil {
		_ = s.Close()
	}
	if s != nil || !errors.Is(err, errUnsupportedSchema) {
		t.Fatalf("unsupported WAL database opened: %v", err)
	}
	assertCompatibilityFile(t, path, mainBytes)
	assertCompatibilityFile(t, path+"-wal", walBytes)
}

func assertCompatibilityRecords(t *testing.T, s *Store) {
	t.Helper()
	ctx := context.Background()
	record, err := s.Get(ctx, "execution_plans", "fixture-plan")
	if err != nil || record.Version != 4 {
		t.Fatalf("plan resource version: %d, %v", record.Version, err)
	}
	plan, err := Decode[model.ExecutionPlan](record)
	if err != nil || plan.Stage != "paused" || plan.PlanVersion != 2 || plan.ResumeStage != "implementation" ||
		plan.Wait == nil || plan.Wait.Kind != "human_decision" || plan.Wait.ResumeStage != "implementation" ||
		plan.Wait.PlanVersion != 2 || plan.Wait.PolicyHash != "fixture-policy" || plan.LastAttemptID != "fixture-attempt" {
		t.Fatalf("paused plan and its wait: %+v, %v", plan, err)
	}
	wantBudget := model.BudgetPolicy{MaxAttempts: 5, MaxRuntimeSeconds: 900, MaxTokens: 700, AttemptTokens: 140}
	if plan.Budget == nil || *plan.Budget != wantBudget {
		t.Fatalf("plan budget: %+v", plan.Budget)
	}
	assertCompatibilityApproval(t, s, plan)
	assertCompatibilityEvidence(t, s)
	assertCompatibilityUsage(t, s)

	events, err := s.Events(ctx, 6, 10)
	if err != nil || len(events) != 1 || events[0].ID != 7 || events[0].ResourceID != plan.ID || !bytes.Equal(events[0].Data, record.Data) {
		t.Fatalf("ordered resource events: %+v, %v", events, err)
	}
	assertCompatibilityReceipt(t, s, "fixture-key", "fixture-request", 202, `{"id":"fixture-plan"}`)
	if _, _, err := s.Idempotent(ctx, "fixture-key", "different"); !errors.Is(err, ErrConflict) {
		t.Fatalf("idempotency fingerprint changed: %v", err)
	}
}

func assertCompatibilityApproval(t *testing.T, s *Store, plan model.ExecutionPlan) {
	t.Helper()
	if plan.Plan == nil || !reflect.DeepEqual(plan.Plan.Scope, []string{"docs/fixture.md"}) || plan.Plan.Approval == nil {
		t.Fatalf("plan scope and approval: %+v", plan.Plan)
	}
	approval := plan.Plan.Approval
	if approval.PlanVersion != 2 || approval.DocumentHash != "fixture-document" || approval.ConfigurationHash != "fixture-configuration" {
		t.Fatalf("plan approval identity: %+v", approval)
	}
	var version int
	var document, configuration string
	err := s.DB.QueryRow("SELECT plan_version, document_hash, configuration_hash FROM plan_versions WHERE version_id='fixture-plan:2'").
		Scan(&version, &document, &configuration)
	if err != nil || version != approval.PlanVersion || document != approval.DocumentHash || configuration != approval.ConfigurationHash {
		t.Fatalf("immutable plan version: %d %q %q, %v", version, document, configuration, err)
	}
}

func assertCompatibilityEvidence(t *testing.T, s *Store) {
	t.Helper()
	ctx := context.Background()
	const body = "fixture evidence"
	events, err := s.AttemptEvents(ctx, "fixture-attempt", 2, 10)
	if err != nil || len(events) != 1 || events[0].Sequence != 3 || events[0].Artifact == nil || events[0].Artifact.ID != "fixture-artifact" {
		t.Fatalf("attempt event and artifact link: %+v, %v", events, err)
	}
	artifact, content, err := s.Artifact(ctx, events[0].Artifact.ID)
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte(body)))
	if err != nil || string(content) != body || artifact.SHA256 != hash || artifact.StoredBytes != len(body) ||
		artifact.AttemptID != "fixture-attempt" || artifact.OwnerKind != "sessions" || artifact.Truncated {
		t.Fatalf("retained artifact: %+v %q, %v", artifact, content, err)
	}
}

func assertCompatibilityUsage(t *testing.T, s *Store) {
	t.Helper()
	report, err := s.TaskUsage(context.Background(), "fixture-plan")
	if err != nil || report.TotalTokens != 120 || report.UnknownCostAttempts != 2 ||
		report.UncertainAttempts != 1 || report.ReservedTokens != 140 || report.ReservedRuntimeSeconds != 60 ||
		len(report.Entries) != 1 || report.Entries[0].Delta == nil {
		t.Fatalf("budget and usage accounting: %+v, %v", report, err)
	}
	if usage := report.Entries[0].Delta; usage.Cost != nil || usage.CacheWriteTokens != nil {
		t.Fatalf("historically absent usage data must stay unknown: %+v", usage)
	}
}

func assertCompatibilityReceipt(t *testing.T, s *Store, key, fingerprint string, status int, body string) {
	t.Helper()
	gotStatus, gotBody, err := s.Idempotent(context.Background(), key, fingerprint)
	if err != nil || gotStatus != status || string(gotBody) != body {
		t.Fatalf("receipt %s: %d %q, %v", key, gotStatus, gotBody, err)
	}
}

func assertSchemaVersion(t *testing.T, s *Store, want int) {
	t.Helper()
	var version int
	if err := s.DB.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != want {
		t.Fatalf("schema version: got %d, want %d (%v)", version, want, err)
	}
}

func fixtureSQL(t *testing.T, filename string) string {
	t.Helper()
	return string(readCompatibilityFile(t, filepath.Join(historicalFixture, filename)))
}

func createCompatibilityDB(t *testing.T, path, script string) {
	t.Helper()
	dsn, err := sqliteURI(path, false)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	_, seedErr := db.Exec(script)
	if err := errors.Join(seedErr, db.Close()); err != nil {
		t.Fatal(err)
	}
}

func openCompatibilityStore(t *testing.T, open func(string) (*Store, error), path string) *Store {
	t.Helper()
	s, err := open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func closeCompatibilityStore(t *testing.T, s *Store) {
	t.Helper()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

func writeCompatibilityCopy(t *testing.T, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "whirlwind.db")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func readCompatibilityFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func assertCompatibilityFile(t *testing.T, path string, want []byte) {
	t.Helper()
	if !bytes.Equal(readCompatibilityFile(t, path), want) {
		t.Fatalf("database changed: %s", path)
	}
}
