package store

import (
	"context"
	"errors"
	"sync"
	"testing"

	"whirlwind/internal/model"
)

func TestWholeTaskUsageWithLateCumulativeBaseline(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	const task, project, operation = "fixture-task", "fixture-project", "fixture-operation"
	budget := model.BudgetPolicy{MaxAttempts: 12, MaxRuntimeSeconds: 600, VerificationAttempts: 1, VerificationRuntimeSeconds: 10, AttemptTokens: 200, AttemptCost: 3}
	reservation := model.BudgetReservation{
		AttemptID: "abandoned", TaskID: task, ProjectID: project, OperationID: operation,
		Role: "code", Stage: "coding", Owner: "old", RuntimeSeconds: 10,
	}
	if err := s.ReserveBudget(ctx, reservation, budget); err != nil {
		t.Fatal(err)
	}
	if err := s.RecoverInterrupted(ctx, "new"); err != nil {
		t.Fatal(err)
	}
	knownPlanCost, zeroCost := 2.0, 0.0
	zeroTokens, initial, retry, repaired := int64(0), int64(100), int64(140), int64(150)
	input, output, nextInput, nextOutput := int64(70), int64(30), int64(95), int64(45)
	cached, written, nextCached, nextWritten := int64(10), int64(4), int64(13), int64(6)
	entries := []model.UsageEntry{
		{AttemptID: "planning", Role: "plan", Stage: "planning", Usage: &model.Usage{Scope: "attempt", Cost: &knownPlanCost}},
		{AttemptID: "unavailable", Role: "code", Stage: "coding", Kind: "preflight", Usage: &model.Usage{Scope: "attempt", TotalTokens: &zeroTokens, Cost: &zeroCost}},
		{AttemptID: "retry", Role: "code", Stage: "coding", Resumed: true, ResumedFromAttemptID: "abandoned", Usage: &model.Usage{Scope: "session", TotalTokens: &retry, InputTokens: &nextInput, OutputTokens: &nextOutput, CachedTokens: &nextCached, CacheWriteTokens: &nextWritten}},
		{AttemptID: "review", Role: "review", Stage: "review"},
		{AttemptID: "repair", Role: "code", Stage: "repair", Resumed: true, ResumedFromAttemptID: "retry", Usage: &model.Usage{Scope: "session", TotalTokens: &repaired}},
		{AttemptID: "verification", Role: "verify", Stage: "repair", Kind: "verification", ElapsedMS: 45},
		{AttemptID: "submission", Role: "finalizer", Stage: "submitting"},
		{AttemptID: "abandoned", Role: "code", Stage: "coding", Usage: &model.Usage{Scope: "session", TotalTokens: &initial, InputTokens: &input, OutputTokens: &output, CachedTokens: &cached, CacheWriteTokens: &written}},
	}
	for i := range entries {
		entry := &entries[i]
		entry.TaskID, entry.ProjectID, entry.OperationID = task, project, operation
		if entry.Usage != nil && entry.Usage.Scope == "session" {
			entry.Provider, entry.Model, entry.SessionID = "inert", "fixture", "session"
		}
	}
	late := entries[len(entries)-1]
	for _, entry := range entries[:len(entries)-1] {
		if err := s.SettleUsage(ctx, entry); err != nil {
			t.Fatal(err)
		}
	}
	before, err := s.TaskUsage(ctx, task)
	if err != nil || before.TotalTokens != 10 || before.ReservedTokens != 200 || before.ReservedCost != 3 ||
		before.UnknownTokenAttempts != 5 || before.UncertainAttempts != 1 {
		t.Fatalf("usage before late snapshot: %+v (%v)", before, err)
	}

	// Replays can race with the first settlement for the earlier attempt.
	var wg sync.WaitGroup
	start := make(chan struct{})
	for _, entry := range []model.UsageEntry{late, entries[2], entries[4], late} {
		wg.Go(func() {
			<-start
			if err := s.SettleUsage(ctx, entry); err != nil {
				t.Error(err)
			}
		})
	}
	close(start)
	wg.Wait()
	after, err := s.TaskUsage(ctx, task)
	if err != nil || after.Attempts != 6 || after.VerificationRuns != 1 || after.PreflightFailures != 1 ||
		after.TotalTokens != 150 || after.InputTokens != 95 || after.OutputTokens != 45 || after.Cost != 2 || after.CachedTokens != 13 || after.CacheWriteTokens != 6 ||
		after.UnknownTokenAttempts != 3 || after.UnknownCostAttempts != 5 || after.ReservedTokens != 0 ||
		after.ReservedCost != 3 || after.UncertainAttempts != 1 || after.ElapsedMS != 45 {
		t.Fatalf("usage after late snapshot: %+v (%v)", after, err)
	}
	wantDeltas := map[string]int64{"unavailable": 0, "abandoned": 100, "retry": 40, "repair": 10}
	var sum int64
	for _, entry := range after.Entries {
		if entry.TaskID != task || entry.ProjectID != project || entry.OperationID != operation || entry.Stage == "" {
			t.Fatalf("usage missing attribution: %+v", entry)
		}
		if want, known := wantDeltas[entry.AttemptID]; known {
			if entry.Delta == nil || entry.Delta.TotalTokens == nil || *entry.Delta.TotalTokens != want {
				t.Fatalf("attempt %s should account for %d tokens: %+v", entry.AttemptID, want, entry.Delta)
			}
			sum += *entry.Delta.TotalTokens
		} else if entry.Delta != nil && entry.Delta.TotalTokens != nil {
			t.Fatalf("invented tokens for %s: %+v", entry.AttemptID, entry.Delta)
		}
		if entry.AttemptID == "retry" && *entry.Usage.TotalTokens != retry {
			t.Fatal("raw retry snapshot was rewritten")
		}
	}
	if len(after.Entries) != len(entries) || sum != after.TotalTokens {
		t.Fatalf("ledger entries=%d, attempt sum=%d, report=%d", len(after.Entries), sum, after.TotalTokens)
	}
	if held := after.UncertainReservations[0]; held.EstimatedTokens != 200 || held.EstimatedCost != 3 {
		t.Fatalf("settlement discarded the admission estimates: %+v", held)
	}

	operatorCost, elapsed := 0.75, int64(5)
	changes, err := s.ReconciliationChanges(ctx, task, late.AttemptID, &model.Usage{Scope: "attempt", Cost: &operatorCost}, &elapsed)
	if err == nil {
		err = s.Write(ctx, changes, nil)
	}
	if err != nil {
		t.Fatal(err)
	}
	final, err := s.TaskUsage(ctx, task)
	if err != nil || final.TotalTokens != 150 || final.Cost != 2.75 || final.ReservedCost != 0 ||
		final.UnknownCostAttempts != 4 || final.UncertainAttempts != 0 || final.ElapsedMS != 50 {
		t.Fatalf("usage after operator fills missing cost: %+v (%v)", final, err)
	}
	original := final.Entries[len(final.Entries)-1]
	if original.Usage.Scope != "session" || *original.Usage.TotalTokens != initial ||
		original.OperatorUsage == nil || *original.OperatorUsage.Cost != operatorCost {
		t.Fatalf("operator reconciliation lost provider telemetry: %+v", original)
	}
}

func TestDelayedProviderSettlementFencesPreparedOperatorReconciliation(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	reservation := model.BudgetReservation{AttemptID: "late", TaskID: "task", Status: "uncertain", Tokens: 20, Cost: 5}
	if err := s.Put(ctx, "budget_reservations", reservation.AttemptID, reservation, 0); err != nil {
		t.Fatal(err)
	}
	operatorTokens, providerTokens, elapsed := int64(15), int64(12), int64(5)
	changes, err := s.ReconciliationChanges(ctx, reservation.TaskID, reservation.AttemptID,
		&model.Usage{Scope: "attempt", TotalTokens: &operatorTokens}, &elapsed)
	if err != nil {
		t.Fatal(err)
	}

	settled := make(chan error, 1)
	go func() {
		settled <- s.SettleUsage(ctx, model.UsageEntry{AttemptID: reservation.AttemptID, TaskID: reservation.TaskID,
			Usage: &model.Usage{Scope: "attempt", TotalTokens: &providerTokens}})
	}()
	if err := <-settled; err != nil {
		t.Fatal(err)
	}
	if err := s.Write(ctx, changes, nil); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale prepared reconciliation returned %v", err)
	}
	report, err := s.TaskUsage(ctx, reservation.TaskID)
	if err != nil || report.Attempts != 1 || report.TotalTokens != providerTokens || report.ReservedTokens != 0 ||
		report.ReservedCost != 5 || report.UnknownCostAttempts != 1 || report.UncertainAttempts != 1 {
		t.Fatalf("stale reconciliation changed settled usage: %+v (%v)", report, err)
	}
}
