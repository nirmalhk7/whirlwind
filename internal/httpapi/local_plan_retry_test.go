package httpapi

import (
	"errors"
	"strings"
	"testing"

	"whirlwind/internal/control"
	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

func TestLocalPlanRetryPreservesApprovalAndCheckpoints(t *testing.T) {
	s := setup(t)
	plan := failedLocalRetryPlan()
	err := s.Store.Put(t.Context(), "execution_plans", plan.ID, plan, 0)
	if err != nil {
		t.Fatal(err)
	}
	command := LocalCommand{Operation: control.PlanRetryOperation, ProjectID: plan.ProjectID, PlanID: plan.ID, ExpectedVersion: 1, IdempotencyKey: "retry"}
	receipt, err := s.ExecuteLocal(t.Context(), command)
	if err != nil {
		t.Fatal(err)
	}
	replay, err := s.ExecuteLocal(t.Context(), command)
	if err != nil || string(receipt) != string(replay) {
		t.Fatalf("retry was not idempotent: %v", err)
	}
	current, err := s.Store.Get(t.Context(), "execution_plans", plan.ID)
	if err != nil {
		t.Fatal(err)
	}
	resumed, err := store.Decode[model.ExecutionPlan](current)
	if err != nil {
		t.Fatal(err)
	}
	if current.Version != 2 || resumed.ID != plan.ID || resumed.Stage != plan.ResumeStage || resumed.Error != "" ||
		resumed.PlanVersion != plan.PlanVersion || resumed.ApprovedPlanHash() != plan.ApprovedPlanHash() ||
		resumed.Worktree != plan.Worktree || resumed.VerificationID != plan.VerificationID ||
		resumed.RecoveryGeneration != plan.RecoveryGeneration+1 || resumed.EligibilityOverride {
		t.Fatalf("retry lost checkpoint or changed approved scope: %#v", resumed)
	}
	command.IdempotencyKey = "retry-a-stale-view"
	if _, err := s.ExecuteLocal(t.Context(), command); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("stale dashboard version retried the task again")
	}
}

func TestLocalPlanRetryRejectsNonFailureAndUnapprovedStates(t *testing.T) {
	for _, tc := range []struct {
		name  string
		alter func(*model.ExecutionPlan)
	}{
		{"human decision", func(p *model.ExecutionPlan) {
			p.Wait = &model.ExecutionPlanWait{Kind: "human_decision", AttemptID: "decision"}
		}},
		{"manual pause", func(p *model.ExecutionPlan) { p.Error = "Paused by user" }},
		{"planning", func(p *model.ExecutionPlan) { p.ResumeStage = "planning" }},
		{"approval required", func(p *model.ExecutionPlan) { p.PlanDocument.ApprovedHash = "" }},
		{"completed", func(p *model.ExecutionPlan) { p.Stage = "complete" }},
		{"possible prior publication", func(p *model.ExecutionPlan) { p.Submission = &model.Submission{} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := setup(t)
			plan := failedLocalRetryPlan()
			tc.alter(&plan)
			if err := s.Store.Put(t.Context(), "execution_plans", plan.ID, plan, 0); err != nil {
				t.Fatal(err)
			}
			_, err := s.ExecuteLocal(t.Context(), LocalCommand{
				Operation: control.PlanRetryOperation, ProjectID: plan.ProjectID, PlanID: plan.ID,
				ExpectedVersion: 1, IdempotencyKey: "not-eligible",
			})
			if err == nil || !strings.Contains(err.Error(), "no retryable failed stage") {
				t.Fatalf("invalid retry: %v", err)
			}
			record, err := s.Store.Get(t.Context(), "execution_plans", plan.ID)
			if err != nil || record.Version != 1 {
				t.Fatalf("rejected retry mutated the plan: %+v %v", record, err)
			}
		})
	}
}

func failedLocalRetryPlan() model.ExecutionPlan {
	return model.ExecutionPlan{
		ID: "plan", ProjectID: "p", Stage: "error", ResumeStage: "review", PlanVersion: 3,
		Error: "Review adapter failed", Worktree: "/tmp/fixture", VerificationID: "verified", RecoveryGeneration: 2,
		Selection: &model.SelectionAuthorization{CandidateID: "idea", SelectedAt: "now"},
		Plan:      &model.PlanSpecification{Objective: "Approved scope"}, PlanDocument: &model.PlanDocument{ApprovedHash: "approved"},
	}
}

func TestLocalPlanRetryDoesNotGrantIssueEligibilityOverride(t *testing.T) {
	for _, tc := range []struct {
		name     string
		override bool
	}{
		{"newly ineligible", false},
		{"explicit override already recorded", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := setup(t)
			plan := failedLocalRetryPlan()
			plan.Issue = model.Issue{Number: 42, State: "CLOSED"}
			plan.EligibilityOverride = tc.override
			if err := s.Store.Put(t.Context(), "execution_plans", plan.ID, plan, 0); err != nil {
				t.Fatal(err)
			}
			command := LocalCommand{Operation: control.PlanRetryOperation, ProjectID: plan.ProjectID, PlanID: plan.ID, ExpectedVersion: 1, IdempotencyKey: "retry-labeled"}
			_, retryErr := s.ExecuteLocal(t.Context(), command)
			record, err := s.Store.Get(t.Context(), "execution_plans", plan.ID)
			if err != nil {
				t.Fatal(err)
			}
			got, err := store.Decode[model.ExecutionPlan](record)
			if err != nil {
				t.Fatal(err)
			}
			if tc.override {
				if retryErr != nil || !got.EligibilityOverride || got.Stage != plan.ResumeStage || record.Version != 2 {
					t.Fatalf("existing explicit override lost: version %d, stage %q, override %t, err %v", record.Version, got.Stage, got.EligibilityOverride, retryErr)
				}
				return
			}
			if retryErr == nil || got.EligibilityOverride || got.Stage != plan.Stage || record.Version != 1 {
				t.Fatalf("ineligible issue gained authority: version %d, stage %q, override %t, err %v", record.Version, got.Stage, got.EligibilityOverride, retryErr)
			}
			command.Operation, command.IdempotencyKey = "plan.resume", "explicit-resume"
			if _, err := s.ExecuteLocal(t.Context(), command); err != nil {
				t.Fatalf("explicit Resume semantics changed: %v", err)
			}
		})
	}
}
