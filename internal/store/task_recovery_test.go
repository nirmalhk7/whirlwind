package store

import (
	"testing"

	"whirlwind/internal/model"
)

func TestRecoveryBudgetSeparatesKnownHeadroomAndUnknownCost(t *testing.T) {
	policy := &model.BudgetPolicy{MaxTokens: 1000, MaxCost: 10}
	report := model.UsageReport{TotalTokens: 125, ReservedTokens: 100, Cost: 2, ReservedCost: 3, UnknownCostAttempts: 1}
	view := recoveryBudget(policy, "saved_task", report)
	if view.RemainingTokens == nil || *view.RemainingTokens != 775 || view.RemainingCost != nil {
		t.Fatalf("unexpected budget headroom: %+v", view)
	}
	report.UnknownCostAttempts = 0
	view = recoveryBudget(policy, "saved_task", report)
	if view.RemainingCost == nil || *view.RemainingCost != 5 {
		t.Fatalf("unexpected known cost headroom: %+v", view)
	}
}

func TestRecoveryDecisionIgnoresStaleWait(t *testing.T) {
	task := model.ExecutionPlan{Stage: "waiting_quota", PlanVersion: 3, Wait: &model.ExecutionPlanWait{
		Reason: "old blocker", PlanVersion: 2, NextCheckAt: "2099-01-01T00:00:00Z",
	}}
	blocker, action, nextCheck := recoveryDecision(task, model.Project{}, false)
	if blocker == task.Wait.Reason || action == "" || nextCheck != "" {
		t.Fatalf("stale wait leaked into recovery: %q %q %q", blocker, action, nextCheck)
	}
}
