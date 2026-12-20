package workflow

import (
	"context"
	"errors"
	"strings"

	"whirlwind/internal/model"
	"whirlwind/internal/provider"
	"whirlwind/internal/store"
)

func (step *taskStep) finishScopedLocalDelivery() (bool, error) {
	delivery := step.task.Delivery
	if err := prepareScopedDeliveryWorktree(step.ctx, delivery); err != nil {
		return true, err
	}
	prompt := "Inspect the exact accepted code version in this read-only worktree. Invoke finalize_delivery with an empty object to publish its local delivery reference. Only that trusted operation may finalize; do not edit files or run Git writes. No remote operations." +
		finalizerReportInstructions(step.project.Path, delivery) +
		"\nUnmet requirements: " + jsonText(delivery.UnmetRequirements) +
		"\nPlan:\n" + step.approvedPlanPrompt() +
		"\nReview: " + jsonText(delivery.Adherence) +
		"\nVerification ID: " + delivery.VerificationID +
		"\nAccepted commit: " + delivery.ReviewedCommit +
		"\nInspect the accepted diff in this worktree with: git diff --binary " + delivery.Base + "..." + delivery.ReviewedCommit
	out, err := step.agent(step.ctx, step.project, step.task, provider.Input{Role: "finalizer", Purpose: "local_finalization", CWD: delivery.Worktree, Prompt: prompt, ReadOnly: true})
	if err != nil {
		return true, err
	}
	record, err := step.Store.Get(step.ctx, "finalizations", finalizationKey(step.task))
	if err != nil {
		return true, errors.Join(errors.New("missing operation: Finalizer must invoke the scoped finalization operation before completing delivery"), err)
	}
	receipt, err := store.Decode[model.LocalFinalization](record)
	expected := finalizationIntent(step.task)
	expected.Commit = receipt.Commit
	if err != nil || receipt.Commit == "" || receipt != expected {
		return true, errors.New("scoped finalization operation receipt mismatch")
	}
	if strings.TrimSpace(out.Text) == "" {
		return true, errors.New("missing summary: Finalizer returned empty delivery summary")
	}
	if err := prepareScopedDeliveryWorktree(step.ctx, delivery); err != nil {
		return true, err
	}
	if err := validateFinalizationReference(step.ctx, delivery.OriginalWorktree, receipt); err != nil {
		return true, err
	}
	return step.saveDeliveryAndClean(receipt.Commit, out.AttemptID)
}

func finalizerReportInstructions(projectPath string, delivery *model.LocalDelivery) string {
	return "\n\nIf delivery is blocked, identify the failed operation and next safe action; do not claim it succeeded. On success: Return only the following Bash checkout command in the final report. Do not execute it.\n\n" +
		delivery.CheckoutCommand(projectPath)
}

func prepareScopedDeliveryWorktree(ctx context.Context, delivery *model.LocalDelivery) error {
	source, err := submissionPath(delivery.OriginalWorktree)
	if err != nil {
		return err
	}
	target, err := submissionPath(delivery.Worktree)
	if err != nil {
		return err
	}
	if source == target {
		return errors.New("local delivery requires a distinct worktree")
	}
	if err := ensureDetachedDeliveryWorktree(ctx, source, target, delivery.ReviewedCommit); err != nil {
		return err
	}
	return validateSubmissionTree(ctx, source, target, delivery.ReviewedCommit)
}
