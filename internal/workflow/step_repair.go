package workflow

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"whirlwind/internal/model"
	"whirlwind/internal/provider"
	"whirlwind/internal/store"
	"whirlwind/internal/verification"
	"whirlwind/prompts/agents"
)

const repairTDDEvidencePurpose = "repair_tdd_evidence"

var errRepairTDDEvidence = errors.New("dedicated TDD evidence replay did not produce current evidence")

func (step *taskStep) repair() (bool, error) {
	project, err := repairProject(step.project, step.task.Plan)
	if err != nil {
		return true, err
	}
	step.task.Submission = nil
	step.task.Approved = false
	step.task.Approval = nil
	blocker := step.task.Error
	if blocker == "" && localPlanApproved(step.task) && step.task.Base != "" {
		// Resuming a paused plan clears its display error. Recheck the
		// committed candidate so the right repair can still be selected.
		err := step.requireTDDEvidence(step.ctx, step.task)
		if errors.Is(err, errMissingTDDEvidence) {
			blocker = err.Error()
		} else if err != nil {
			return true, err
		}
	}
	purpose := ""
	if strings.HasPrefix(blocker, errMissingTDDEvidence.Error()) {
		purpose = repairTDDEvidencePurpose
	}
	var prompt string
	if focusedHostRepair(step.task, blocker, purpose) {
		prompt = qltyRepairPrompt(errors.New(blocker), step.task.Plan, "")
	} else {
		prompt, err = step.reviewRepairPrompt(blocker, purpose)
		if err != nil {
			return true, err
		}
	}
	out, runErr := step.agent(step.ctx, project, step.task, provider.Input{Role: "code", Purpose: purpose, CWD: step.task.Worktree, Prompt: prompt})
	if runErr != nil {
		return true, runErr
	}
	step.task.LastAttemptID = out.AttemptID
	step.task.ImplementationAttempts = append(step.task.ImplementationAttempts, out.AttemptID)
	if err = step.commit(step.ctx, project, step.task.Worktree, "Address review findings"); err != nil {
		return true, err
	}
	if purpose == repairTDDEvidencePurpose {
		if err = step.requireTDDEvidence(step.ctx, step.task); err != nil {
			return true, fmt.Errorf("%w: %w; Committed check IDs: %s", errRepairTDDEvidence, err, jsonText(capabilityCheckIDs(step.project.Policy)))
		}
	}
	if err = step.verifyRepair(); err != nil {
		return true, err
	}
	return false, nil
}

func focusedHostRepair(task model.ExecutionPlan, blocker, purpose string) bool {
	return task.HostCheckFailures > 0 && blocker != "" && purpose == ""
}

func (step *taskStep) reviewRepairPrompt(blocker, purpose string) (string, error) {
	replayPaths, err := step.repairReplayPaths()
	if err != nil {
		return "", err
	}
	prompt, err := agents.Render("repair", map[string]string{
		"Plan": step.approvedPlanPrompt(), "Base": step.task.Base, "ReplayPaths": replayPaths,
		"VerificationFailure": blocker, "EvidenceReplay": purpose,
		"Findings": step.latestReview(step.ctx, fmt.Sprintf("%s:%d", step.task.ID, step.task.PlanVersion)),
		"Handoff":  jsonText(step.task.Handoff),
	})
	if err == nil && purpose == repairTDDEvidencePurpose {
		prompt += step.repairEvidenceCheckIDs()
	}
	return prompt, err
}

func (step *taskStep) repairEvidenceCheckIDs() string {
	return "\nUse run_check with {\"check_id\":\"exact ID\"}. Committed check IDs: " + jsonText(capabilityCheckIDs(step.project.Policy))
}

func (step *taskStep) repairReplayPaths() (string, error) {
	if step.task.Base == "" {
		return "", nil
	}
	paths, err := tddChangedFiles(step.ctx, step.task.Worktree, step.task.Base, "HEAD")
	if err != nil {
		return "", err
	}
	paths = slices.DeleteFunc(paths, func(path string) bool { return path == "" || testPath(path) })
	if len(paths) == 0 {
		return "", nil
	}
	return jsonText(paths), nil
}

func repairProject(project model.Project, plan *model.PlanSpecification) (model.Project, error) {
	if plan == nil {
		return project, errors.New("repair requires an approved plan")
	}
	if err := ValidateUnitScopes(project, plan.Units); err != nil {
		return project, err
	}
	return project, nil
}

func (step *taskStep) verifyRepair() error {
	if err := step.verify(step.ctx, step.project, &step.task); err != nil {
		if errors.Is(err, store.ErrPersistence) || errors.Is(err, verification.ErrJobSetup) {
			return err
		}
		return step.persistHostCheckRepair(err)
	}
	if err := step.requireIntegratedQlty(step.ctx, step.project, &step.task); err != nil {
		if !errors.Is(err, verification.ErrQltyRegression) {
			return err
		}
		return step.persistHostCheckRepair(err)
	}
	step.task.HostCheckFailures = 0
	step.task.ChecksPassed = true
	step.task.Stage = "review"
	step.task.Error = ""
	return nil
}

func (step *taskStep) persistHostCheckRepair(failure error) error {
	if err := scheduleHostCheckRepair(&step.task, failure); err != nil {
		return err
	}
	return step.progress(step.ctx, &step.task)
}
