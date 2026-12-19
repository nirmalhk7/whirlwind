package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"whirlwind/internal/model"
)

type recoverySettings struct {
	Stopped   bool                    `json:"stopped"`
	Admission model.AdmissionSettings `json:"admission"`
}

// ReadTaskRecovery uses a single read transaction over the persisted records.
// It does not invoke settings refresh, provider probes, or workflow transitions.
func ReadTaskRecovery(ctx context.Context, db *sql.DB, id string) (model.TaskRecovery, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return model.TaskRecovery{}, err
	}
	defer func() { _ = tx.Rollback() }()
	task, version, err := txResource[model.ExecutionPlan](ctx, tx, "execution_plans", id)
	if err != nil {
		return model.TaskRecovery{}, err
	}
	project, _, err := txResource[model.Project](ctx, tx, "projects", task.ProjectID)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return model.TaskRecovery{}, err
	}
	settings, _, err := txResource[recoverySettings](ctx, tx, "settings", "global")
	if err != nil && !errors.Is(err, ErrNotFound) {
		return model.TaskRecovery{}, err
	}
	usage, err := taskUsageTx(ctx, tx, id)
	if err != nil {
		return model.TaskRecovery{}, err
	}
	policy, source := savedRecoveryBudget(task, project, settings)
	view := model.TaskRecovery{
		IdeaCRC32: model.IdeaCRC32(task.IdeaID), PlanID: id, RecordVersion: version, PlanVersion: task.PlanVersion, Stage: task.Stage,
		Budget: recoveryBudget(policy, source, usage),
	}
	view.Blocker, view.NextAction, view.NextCheckAt = recoveryDecision(task, project, settings.Stopped)
	return view, nil
}

func savedRecoveryBudget(task model.ExecutionPlan, project model.Project, settings recoverySettings) (*model.BudgetPolicy, string) {
	switch {
	case task.Budget != nil:
		return task.Budget, "saved_task"
	case project.Policy.Budget != nil:
		return project.Policy.Budget, "saved_project_policy"
	case project.ID == "" || (project.ManagedPolicy && project.PolicyHash == ""):
		return nil, "project_allowance_unavailable"
	case settings.Admission.DefaultBudget != nil:
		return settings.Admission.DefaultBudget, "saved_default"
	default:
		return nil, "unconfigured"
	}
}

func recoveryBudget(policy *model.BudgetPolicy, source string, usage model.UsageReport) model.RecoveryBudget {
	result := model.RecoveryBudget{
		Source: source, KnownTokens: usage.TotalTokens, KnownCost: usage.Cost,
		ReservedTokens: usage.ReservedTokens, ReservedCost: usage.ReservedCost,
		UnknownTokenAttempts: usage.UnknownTokenAttempts, UnknownCostAttempts: usage.UnknownCostAttempts,
		UncertainReservations: usage.UncertainAttempts,
	}
	if policy == nil {
		return result
	}
	result.TokenLimit, result.CostLimit = policy.MaxTokens, policy.MaxCost
	if policy.MaxTokens > 0 && usage.UnknownTokenAttempts == 0 && usage.UncertainAttempts == 0 {
		remaining := max(int64(0), max(int64(0), policy.MaxTokens-usage.TotalTokens)-usage.ReservedTokens)
		result.RemainingTokens = &remaining
	}
	if policy.MaxCost > 0 && usage.UnknownCostAttempts == 0 && usage.UncertainAttempts == 0 {
		remaining := max(0, policy.MaxCost-usage.Cost-usage.ReservedCost)
		result.RemainingCost = &remaining
	}
	return result
}

func recoveryDecision(task model.ExecutionPlan, project model.Project, stopped bool) (blocker, action, nextCheck string) {
	switch task.Stage {
	case "paused", "error":
		return pausedRecoveryDecision(task, project, stopped)
	case "waiting_quota":
		if task.Wait == nil || task.Wait.PlanVersion != task.PlanVersion ||
			(task.Wait.PolicyHash != "" && task.Wait.PolicyHash != project.PolicyHash) {
			return "Current wait details are unavailable or stale.", "Inspect the current plan and policy before deciding how to proceed.", ""
		}
		switch {
		case stopped:
			return task.Wait.Reason, "Review runner controls. The supervisor rechecks capacity when runners are enabled.", ""
		case project.Paused:
			return task.Wait.Reason, "Review the project pause. The supervisor rechecks capacity after the project resumes.", ""
		default:
			return task.Wait.Reason, "Wait for the supervisor to recheck provider capacity.", task.Wait.NextCheckAt
		}
	case "plan_approval":
		return "Plan approval is pending.", "Review the saved plan in Inbox.", ""
	case "approval":
		return "Approval of the reviewed candidate is pending.", "Inspect the saved candidate and its evidence before deciding.", ""
	case "questions":
		return "A scope decision is pending.", "Inspect the pending clarification.", ""
	}
	if task.Cancelled() {
		return "", "Start new work explicitly if needed.", ""
	}
	if task.Stage == "complete" || task.Stage == "pr_created" {
		return "", "Inspect the recorded delivery and evidence.", ""
	}
	if stopped {
		return "Runners are paused.", "Review runner controls.", ""
	}
	if project.Paused {
		return "The project is paused.", "Review the project pause.", ""
	}
	return "", "Inspect the current plan and saved evidence.", ""
}

func pausedRecoveryDecision(task model.ExecutionPlan, project model.Project, stopped bool) (string, string, string) {
	blocker := task.Error
	if strings.TrimSpace(blocker) == "" {
		blocker = "The plan is paused."
	}
	if task.Wait != nil && task.Wait.PlanVersion == task.PlanVersion &&
		(task.Wait.PolicyHash == "" || task.Wait.PolicyHash == project.PolicyHash) &&
		(task.Error == "" || task.Error == "Human decision pending") && task.Wait.AttemptID != "" && task.Wait.Kind == "human_decision" {
		return blocker, "Review the pending question or permission request in Inbox.", ""
	}
	if stopped || project.Paused {
		return blocker, "Review the runner or project pause before resuming.", ""
	}
	if task.IdeaID != "" && task.ResumeStage == "planning" {
		return blocker, "Review the blocker and use Retry planning in Inbox if another attempt is appropriate.", ""
	}
	return blocker, "Inspect the blocker and review whether the plan is ready to resume.", ""
}
