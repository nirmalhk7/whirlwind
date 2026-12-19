package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

const (
	recoveryReportName    = "recovery-report.json"
	incompleteRecoverySet = "incomplete_recovery_set"
)

type omittedRecoveryReference struct {
	Kind string `json:"kind"`
	ID   string `json:"id,omitempty"`
}

type taskRecoveryReferences struct {
	PlanID      string                     `json:"plan_id"`
	PlanVersion int                        `json:"plan_version"`
	Stage       string                     `json:"stage"`
	Omitted     []omittedRecoveryReference `json:"omitted"`
}

type stateRecoveryReport struct {
	Diagnostic string                   `json:"diagnostic"`
	Reason     string                   `json:"reason"`
	Tasks      []taskRecoveryReferences `json:"tasks"`
}

func (r *taskRecoveryReferences) add(present bool, kind, id string) {
	if present {
		r.Omitted = append(r.Omitted, omittedRecoveryReference{Kind: kind, ID: id})
	}
}

func writeRecoveryReportWithMembers(ctx context.Context, stage, database string, capturedPlans map[string]bool) (err error) {
	state, err := store.OpenReadOnly(database)
	if err != nil {
		return fmt.Errorf("open SQLite snapshot: %w", err)
	}
	defer func() { err = errors.Join(err, state.Close()) }()
	if err := state.CheckSQLiteSnapshot(ctx); err != nil {
		return err
	}
	tasks, err := auditRecoveryReferencesWithMembers(ctx, state, capturedPlans)
	if err != nil {
		return fmt.Errorf("audit SQLite recovery references: %w", err)
	}
	report := stateRecoveryReport{
		Diagnostic: incompleteRecoverySet,
		Reason:     inspectionOnlyMessage,
		Tasks:      tasks,
	}
	body, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return err
	}
	return writeSnapshotFile(stage, recoveryReportName, string(body)+"\n")
}

// Recorded external paths and native session IDs are used only as presence
// indicators. Never resolve them on this host. Approved plan text is carried
// separately only when its frozen SQLite bytes match the recorded approval hash.
func auditRecoveryReferencesWithMembers(ctx context.Context, state *store.Store, capturedPlans map[string]bool) ([]taskRecoveryReferences, error) {
	plans, err := state.List(ctx, "execution_plans")
	if err != nil {
		return nil, err
	}
	tasks := make([]taskRecoveryReferences, 0)
	for _, record := range plans {
		references, plan, active, err := auditPlanRecoveryReferences(record, capturedPlans)
		if err != nil {
			return nil, err
		}
		if !active {
			continue
		}
		if err := auditUnitWorktrees(ctx, state, &references, plan.Plan); err != nil {
			return nil, err
		}
		tasks = append(tasks, references)
	}
	if len(tasks) > 0 {
		if err := auditRecoveryEvidence(ctx, state, tasks); err != nil {
			return nil, err
		}
	}
	return tasks, nil
}

func auditPlanRecoveryReferences(record model.Record, capturedPlans map[string]bool) (taskRecoveryReferences, model.ExecutionPlan, bool, error) {
	plan, err := store.Decode[model.ExecutionPlan](record)
	if err != nil {
		return taskRecoveryReferences{}, model.ExecutionPlan{}, false, err
	}
	if plan.Cancelled() || plan.Stage == "complete" || plan.Stage == "pr_created" {
		return taskRecoveryReferences{}, plan, false, nil
	}
	refs := taskRecoveryReferences{PlanID: record.ID, PlanVersion: plan.PlanVersion, Stage: plan.Stage, Omitted: []omittedRecoveryReference{}}
	refs.add(plan.ProjectID != "", "project_checkout", plan.ProjectID)
	refs.add(plan.PlanDocument != nil && plan.PlanDocument.Path != "" && !capturedPlans[record.ID], "plan_document", "")
	refs.add(plan.Worktree != "" || plan.Handoff.Worktree != "", "task_worktree", "")
	refs.add(plan.Submission != nil && plan.Submission.OriginalWorktree != "", "submission_worktree", "")
	refs.add(plan.Delivery != nil && (plan.Delivery.Worktree != "" || plan.Delivery.OriginalWorktree != ""), "delivery_worktree", "")
	return refs, plan, true, nil
}

func auditUnitWorktrees(ctx context.Context, state *store.Store, refs *taskRecoveryReferences, plan *model.PlanSpecification) error {
	if plan == nil {
		return nil
	}
	for _, unit := range plan.Units {
		id := model.UnitCheckpointID(refs.PlanID, refs.PlanVersion, unit.ID)
		record, err := state.Get(ctx, "units", id)
		switch {
		case err == nil:
			if unit, err = store.Decode[model.Unit](record); err != nil {
				return err
			}
		case !errors.Is(err, store.ErrNotFound):
			return err
		}
		refs.add(unit.Stage != "integrated" && unit.Worktree != "", "unit_checkpoint_worktree", id)
	}
	return nil
}

func auditRecoveryEvidence(ctx context.Context, state *store.Store, tasks []taskRecoveryReferences) error {
	byPlan := make(map[string]*taskRecoveryReferences, len(tasks))
	for i := range tasks {
		byPlan[tasks[i].PlanID] = &tasks[i]
	}
	if err := auditVerificationJobs(ctx, state, byPlan); err != nil {
		return err
	}
	return auditAttemptSessions(ctx, state, byPlan)
}

func auditVerificationJobs(ctx context.Context, state *store.Store, byPlan map[string]*taskRecoveryReferences) error {
	jobs, err := state.List(ctx, "verification")
	if err != nil {
		return err
	}
	for _, record := range jobs {
		job, err := store.Decode[struct {
			Manifest *struct {
				PlanID      string `json:"plan_id"`
				PlanVersion int    `json:"plan_version"`
				Root        string `json:"root"`
			} `json:"runner_manifest"`
		}](record)
		if err != nil {
			return err
		}
		m := job.Manifest
		if m == nil {
			continue
		}
		if refs := byPlan[m.PlanID]; refs != nil && m.PlanVersion == refs.PlanVersion {
			refs.add(m.Root != "", "verification_job_files", record.ID)
		}
	}
	return nil
}

func auditAttemptSessions(ctx context.Context, state *store.Store, byPlan map[string]*taskRecoveryReferences) error {
	sessions, err := state.List(ctx, "sessions")
	if err != nil {
		return err
	}
	for _, record := range sessions {
		attempt, err := store.Decode[model.Attempt](record)
		if err != nil {
			return err
		}
		if refs := byPlan[attempt.Task]; refs != nil && attempt.PlanVersion == refs.PlanVersion {
			refs.add(attempt.LifecycleFile != "", "runtime_lifecycle_file", record.ID)
			refs.add(attempt.SessionID != "", "provider_session_state", record.ID)
		}
	}
	return nil
}
