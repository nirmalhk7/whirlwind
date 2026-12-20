package workflow

import (
	"context"
	"errors"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

func (e *Engine) SetPlanPaused(ctx context.Context, id string, expected int, paused bool) error {
	if err := e.updatePlanActivity(ctx, id, expected, func(plan *model.ExecutionPlan) error {
		return setPlanPauseState(plan, paused)
	}); err != nil {
		return err
	}
	if paused {
		store.AfterCommit(ctx, func() { e.Stop(id) })
	}
	return nil
}

// RetryFailedPlanStage repeats an approved stage without granting the issue override of explicit Resume.
func (e *Engine) RetryFailedPlanStage(ctx context.Context, id string, expected int) error {
	return e.updatePlanActivity(ctx, id, expected, func(plan *model.ExecutionPlan) error {
		if !plan.CanRetryFailedStage() {
			return errors.New("no retryable failed stage on this approved plan")
		}
		if plan.Issue.Number > 0 && !plan.Issue.Eligible() && !plan.EligibilityOverride {
			return errors.New("issue is not eligible; retry cannot grant an eligibility override")
		}
		return resumePlanStateWithAuthority(plan, false)
	})
}

func (e *Engine) updatePlanActivity(ctx context.Context, id string, expected int, transition func(*model.ExecutionPlan) error) error {
	plan, record, err := loadStepInput(ctx, e.Store, id)
	if err != nil {
		return err
	}
	if record.Version != expected || plan.Cancelled() {
		return store.ErrConflict
	}
	if err := transition(&plan); err != nil {
		return err
	}
	return e.Store.Put(ctx, "execution_plans", id, plan, record.Version)
}

func resumedPlanStage(plan model.ExecutionPlan) string {
	if plan.Plan == nil {
		return "planning"
	}
	if plan.Worktree == "" {
		return "coding"
	}
	for _, unit := range plan.Plan.Units {
		if unit.Stage != "integrated" {
			return "coding"
		}
	}
	return "repair"
}

func setPlanPauseState(plan *model.ExecutionPlan, paused bool) error {
	if paused {
		return pausePlanState(plan)
	}
	return resumePlanState(plan)
}

func pausePlanState(plan *model.ExecutionPlan) error {
	if plan.Stage == "complete" || plan.Stage == "pr_created" {
		return errors.New("completed plan has no active execution to pause")
	}
	if plan.IdeaID != "" && plan.Stage == "planning" {
		return errors.New("active Planner uses planner.cancel; execution pause starts after authoring")
	}
	if plan.Stage != "paused" {
		plan.ResumeStage = plan.Stage
	}
	plan.Stage, plan.Error = "paused", "Paused by user"
	return nil
}

func resumePlanState(plan *model.ExecutionPlan) error {
	return resumePlanStateWithAuthority(plan, true)
}

func resumePlanStateWithAuthority(plan *model.ExecutionPlan, grantOverride bool) error {
	if (plan.Stage != "paused" && plan.Stage != "error") || !plan.HasSelection() || plan.PR != "" {
		return store.ErrConflict
	}
	if plan.IdeaID != "" && plan.ResumeStage == "planning" {
		return errors.New("failed Planner requires explicit idea.retry_planning")
	}
	plan.Stage = resumedPlanStage(*plan)
	if plan.ResumeStage != "" && plan.ResumeStage != "paused" {
		plan.Stage = plan.ResumeStage
	} else if plan.Plan != nil {
		for _, question := range plan.Plan.Questions {
			if question.Answer == "" {
				plan.Stage = "questions"
			}
		}
	}
	plan.Error, plan.ResumeStage = "", ""
	if grantOverride {
		plan.EligibilityOverride = !plan.Issue.Eligible()
	}
	plan.UnchangedFailures, plan.Recoveries, plan.HostCheckFailures = 0, 0, 0
	if err := restoreQuotaWait(plan); err != nil {
		return err
	}
	plan.RecoveryGeneration++
	return nil
}
func restoreQuotaWait(plan *model.ExecutionPlan) error {
	if plan.Stage == "waiting_quota" {
		if plan.Wait == nil || plan.Wait.ResumeStage == "" {
			return errors.New("quota wait metadata unavailable")
		}
		plan.ResumeStage, plan.Error = plan.Wait.ResumeStage, plan.Wait.Reason
	} else {
		plan.Wait = nil
	}
	return nil
}
