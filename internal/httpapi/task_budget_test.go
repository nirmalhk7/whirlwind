package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"

	"whirlwind/internal/model"
)

// A stale writer must not overwrite the allowance another operator already changed.
func TestTaskBudgetMutationRequiresCurrentVersion(t *testing.T) {
	s := setup(t)
	if err := s.Store.Put(context.Background(), "execution_plans", "task", model.ExecutionPlan{ID: "task", Stage: "paused"}, 0); err != nil {
		t.Fatal(err)
	}
	request := func(version, key string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("PATCH", "http://localhost/api/v1/execution_plans/task/budget", bytes.NewBufferString(`{"max_attempts":3,"max_runtime_seconds":60}`))
		r.Header.Set("If-Match", version)
		r.Header.Set("Idempotency-Key", key)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	if w := request("1", "set"); w.Code != 200 {
		t.Fatalf("set budget: %d %s", w.Code, w.Body)
	}
	if w := request("1", "stale"); w.Code != 409 {
		t.Fatalf("stale budget accepted: %d %s", w.Code, w.Body)
	}
	r := httptest.NewRequest("GET", "http://localhost/api/v1/execution_plans/task/budget", nil)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	var out struct {
		Budget model.BudgetPolicy `json:"budget"`
	}
	if json.Unmarshal(w.Body.Bytes(), &out) != nil || out.Budget.MaxAttempts != 3 {
		t.Fatalf("missing configured allowance: %s", w.Body)
	}
}

// Null usage after confirmed termination releases only concurrency; unknown spend survives the API mutation.
func TestBudgetReconciliationRetainsUnknownConsumption(t *testing.T) {
	s := setup(t)
	ctx := context.Background()
	if err := s.Store.Put(ctx, "execution_plans", "t", model.ExecutionPlan{ID: "t", Stage: "paused"}, 0); err != nil {
		t.Fatal(err)
	}
	if err := s.Store.ReserveBudget(ctx, model.BudgetReservation{AttemptID: "a", TaskID: "t", Owner: "old", Pool: "pool"}, model.BudgetPolicy{MaxAttempts: 3, MaxRuntimeSeconds: 60, AttemptTokens: 100}); err != nil {
		t.Fatal(err)
	}
	if err := s.Store.RecoverInterrupted(ctx, "new"); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", "http://localhost/api/v1/execution_plans/t/budget-reconcile", bytes.NewBufferString(`{"attempt_id":"a","confirmed_terminated":true,"usage":null}`))
	r.Header.Set("If-Match", "1")
	r.Header.Set("Idempotency-Key", "reconcile")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatalf("reconcile: %d %s", w.Code, w.Body)
	}
	report, err := s.Store.TaskUsage(ctx, "t")
	if err != nil {
		t.Fatal(err)
	}
	if report.ReservedTokens != 100 || report.UncertainAttempts != 1 || len(report.UncertainReservations) != 1 || report.UncertainReservations[0].Status != "uncertain_released" {
		t.Fatalf("API refunded unknown usage: %+v", report)
	}
}

func TestTaskUsageReconcilesAbandonedStageWithoutInventingCost(t *testing.T) {
	s := setup(t)
	ctx := context.Background()
	if err := s.Store.Put(ctx, "execution_plans", "task", model.ExecutionPlan{ID: "task", Stage: "paused"}, 0); err != nil {
		t.Fatal(err)
	}
	initial, cumulative, cost := int64(100), int64(140), 2.0
	entries := []model.UsageEntry{
		{AttemptID: "plan", TaskID: "task", Role: "plan", Stage: "planning", Usage: &model.Usage{Scope: "attempt", Cost: &cost}},
		{AttemptID: "code", TaskID: "task", Role: "code", Stage: "coding", Provider: "fake", Model: "test", SessionID: "session", Usage: &model.Usage{Scope: "session", TotalTokens: &initial}},
		{AttemptID: "failed-route", TaskID: "task", Role: "review", Stage: "review", Kind: "preflight"},
		{AttemptID: "repair", TaskID: "task", Role: "code", Stage: "repair", Provider: "fake", Model: "test", SessionID: "session", Resumed: true, Usage: &model.Usage{Scope: "session", TotalTokens: &cumulative}},
		{AttemptID: "submit", TaskID: "task", Role: "finalizer", Stage: "submitting"},
	}
	for _, entry := range entries {
		entry.OperationID = "parent"
		if err := s.Store.SettleUsage(ctx, entry); err != nil {
			t.Fatal(err)
		}
	}
	reservation := model.BudgetReservation{
		AttemptID: "review", TaskID: "task", ProjectID: "project", OperationID: "parent", Stage: "review",
		Role: "review", Purpose: "primary", PlanVersion: 3, Status: "uncertain", Tokens: 10, Cost: 3,
	}
	if err := s.Store.Put(ctx, "budget_reservations", reservation.AttemptID, reservation, 0); err != nil {
		t.Fatal(err)
	}
	before := getTaskUsage(t, s)
	if before.TotalTokens != 140 || before.Cost != 2 || before.ReservedTokens != 10 || before.ReservedCost != 3 ||
		before.UnknownTokenAttempts != 3 || before.UnknownCostAttempts != 4 ||
		len(before.UncertainReservations) != 1 || before.UncertainReservations[0] != reservation {
		t.Fatalf("whole task before delayed telemetry: %+v", before)
	}
	for range 2 {
		r := httptest.NewRequest("POST", "http://localhost/api/v1/execution_plans/task/budget-reconcile", bytes.NewBufferString(
			`{"attempt_id":"review","confirmed_terminated":true,"active_runtime_ms":10,"usage":{"scope":"attempt","total_tokens":8}}`))
		r.Header.Set(ifMatchHeader, "1")
		r.Header.Set(idempotencyKeyHeader, "delayed")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatalf("reconcile: %d %s", w.Code, w.Body)
		}
	}
	after := getTaskUsage(t, s)
	if after.TotalTokens != 148 || after.Cost != 2 || after.ReservedTokens != 0 || after.ReservedCost != 3 ||
		after.Attempts != 5 || after.PreflightFailures != 1 || after.UnknownTokenAttempts != 2 ||
		after.UnknownCostAttempts != 4 || after.UncertainAttempts != 1 || len(after.Entries) != 6 {
		t.Fatalf("whole task after replayed partial telemetry: %+v", after)
	}
	var sum int64
	for _, entry := range after.Entries {
		if entry.OperationID != "parent" {
			t.Fatalf("missing parent operation: %+v", entry)
		}
		if entry.Delta != nil && entry.Delta.TotalTokens != nil {
			sum += *entry.Delta.TotalTokens
		}
		if entry.AttemptID == "review" && (entry.ProjectID != "project" || entry.Stage != "review" ||
			entry.Purpose != "primary" || entry.PlanVersion != 3 || entry.Delta == nil || entry.Delta.Cost != nil) {
			t.Fatalf("delayed review lost attribution or uncertainty: %+v", entry)
		}
	}
	if sum != after.TotalTokens {
		t.Fatalf("per-attempt deltas sum to %d, report has %d", sum, after.TotalTokens)
	}
}

func getTaskUsage(t *testing.T, s *Server) model.UsageReport {
	t.Helper()
	r := httptest.NewRequest("GET", "http://localhost/api/v1/execution_plans/task/usage", nil)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	var report model.UsageReport
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &report) != nil {
		t.Fatalf("read task usage: %d %s", w.Code, w.Body)
	}
	return report
}
