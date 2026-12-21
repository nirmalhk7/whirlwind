package workflow

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"whirlwind/internal/model"
	"whirlwind/internal/provider"
	"whirlwind/internal/store"
)

const findingInspectionTimeout = 3 * time.Minute

func (a *agentRun) executeChoiceAttempts(source model.Provider, choice model.AgentChoice) (provider.Output, bool, error) {
	// The inspection checkpoint allows exactly one launch after ordinary route preparation.
	if a.input.Role == "review" && a.input.Purpose == findingInspectionPurpose {
		out, _, _, err := a.runChoiceAttempt(source)
		return out, false, err
	}
	restarts, retryAt, err := a.persistedRestartState(choice)
	if err != nil {
		return provider.Output{}, false, fmt.Errorf("%w: load recovery budget: %w", store.ErrPersistence, err)
	}
	if restarts > 3 {
		return provider.Output{}, true, fmt.Errorf("%s/%s: restart budget exhausted after 3 restarts", source.ID, choice.Model)
	}
	if err := a.resumeChoiceRetry(source, choice, retryAt); err != nil {
		return provider.Output{}, false, err
	}
	return a.runRemainingChoiceAttempts(source, choice, restarts)
}

func (step *taskStep) runFindingInspection(id string, work *model.ReviewInspection) (*model.InspectionResult, string, error) {
	ctx, cancel := context.WithTimeout(step.ctx, findingInspectionTimeout)
	defer cancel()
	view, err := step.openInspectionView(ctx, work)
	if err != nil || view.directory == "" {
		return nil, "", err
	}
	defer os.RemoveAll(view.directory)
	out, runErr := step.agent(ctx, step.project, step.task, provider.Input{
		Role: "review", Purpose: findingInspectionPurpose, OperationID: id,
		CWD: view.directory, Prompt: inspectionPrompt(work), ReadOnly: true,
	})
	if err := step.verifyInspectionView(view, work.Source.Head); err != nil {
		return nil, "", err
	}
	if errors.Is(runErr, ErrHumanDecisionPending) || errors.Is(runErr, store.ErrPersistence) {
		return nil, "", runErr
	}
	if runErr != nil || ctx.Err() != nil {
		return nil, "", nil
	}
	return step.checkedInspectionResult(ctx, work, out), out.AttemptID, nil
}

func (step *taskStep) checkedInspectionResult(ctx context.Context, work *model.ReviewInspection, out provider.Output) *model.InspectionResult {
	result, err := decodeInspectionResult(out.Text)
	if err != nil || out.AttemptID == "" {
		return nil
	}
	if !step.inspectionLineMatches(ctx, work, result) || ctx.Err() != nil {
		return nil
	}
	return &result
}

func (step *taskStep) findingInspectionEvidence(head string) string {
	work := step.task.ReviewInspection
	if work == nil || work.Result == nil || !step.inspectionMatches(work, head) {
		return ""
	}
	return fmt.Sprintf("\nIndependent inspection of finding %q at candidate %s. Judge the finding using the approved requirements and host checks.\n%s",
		work.Finding.ID, head, jsonText(work.Result))
}
