package workflow

import (
	"bytes"
	"context"
	"errors"
	"fmt"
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
	cwd, err := step.reviewerWorktree(work.Source.Head, findingInspectionPurpose)
	if err != nil {
		return nil, "", err
	}
	ctx, cancel := context.WithTimeout(step.ctx, findingInspectionTimeout)
	defer cancel()
	prompt := "Independently inspect this provisional blocking finding in the named file on this immutable candidate. " +
		"Stay within the approved plan. Return JSON {disposition,line,text,summary}. Use confirmed or dismissed, the exact " +
		"1-based file line number and its verbatim text, and a short explanation of whether this finding needs a correction. " +
		"Use the committed file as evidence and leave the source untouched. If uncertain, use confirmed.\nFinding: " +
		jsonText(work.Finding) + "\nApproved plan: " + step.approvedPlanPrompt()
	out, runErr := step.agent(ctx, step.project, step.task, provider.Input{
		Role: "review", Purpose: findingInspectionPurpose, OperationID: id, CWD: cwd, Prompt: prompt, ReadOnly: true,
	})
	if err := step.freshInspectionSnapshot(cwd, work.Source.Head); err != nil {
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

func (step *taskStep) freshInspectionSnapshot(cwd, commit string) error {
	if err := step.ensureReadOnly(commit); err != nil {
		return err
	}
	if cwd == step.task.Worktree {
		return nil
	}
	return validateReviewerSnapshot(step.ctx, step.task.Worktree, cwd, commit)
}

func (step *taskStep) inspectionLineMatches(ctx context.Context, work *model.ReviewInspection, result model.InspectionResult) bool {
	head, file := work.Source.Head, work.Finding.File
	meta, err := flightGit(ctx, step.task.Worktree, head, "ls-tree", head, "--", file)
	if err != nil || !bytes.HasPrefix(meta, []byte("100")) {
		return false
	}
	blob, err := flightGit(ctx, step.task.Worktree, head, "cat-file", "blob", head+":"+file)
	if err != nil || !bytes.Equal(bytes.ToValidUTF8(blob, nil), blob) || bytes.ContainsRune(blob, 0) {
		return false
	}
	line := 0
	for source := range bytes.SplitSeq(blob, []byte("\n")) {
		line++
		if line == result.Line {
			return string(source) == result.Text
		}
	}
	return false
}

func (step *taskStep) findingInspectionEvidence(head string) string {
	work := step.task.ReviewInspection
	if work == nil || work.Result == nil || !step.inspectionMatches(work, head) {
		return ""
	}
	return fmt.Sprintf("\nIndependent inspection of finding %q at candidate %s. Judge the finding using the approved requirements and host checks.\n%s",
		work.Finding.ID, head, jsonText(work.Result))
}
