package workflow

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"whirlwind/internal/github"
	"whirlwind/internal/model"
	"whirlwind/internal/policy"
	"whirlwind/internal/store"
	"whirlwind/internal/verification"
)

// verify reserves capacity, checks diff scope, runs baseline and risk-specific checks, and stores diagnostics in the task handoff.
func (e *Engine) verify(ctx context.Context, p model.Project, t *model.ExecutionPlan) (resultErr error) {
	if p.Policy.OfflineDockerImage != "" && (t.IdeaID == "" || t.PlanDocument == nil) {
		return errors.Join(verification.ErrJobSetup, errors.New("offline verification requires an approved canonical idea plan"))
	}
	var plan model.PlanSpecification
	if t.Plan != nil {
		plan = *t.Plan
	}
	var checks []model.Check
	var err error
	if t.IdeaID != "" {
		if err := validatePlanCommandReferences(p.Policy, plan); err != nil {
			return err
		}
		checks = append([]model.Check{}, p.Policy.Checks...)
	} else {
		checks, err = planVerificationChecks(p.Policy, plan)
		if err != nil {
			return err
		}
	}
	p.Policy.Checks = checks
	if err := e.acquire(ctx, p); err != nil {
		return err
	}
	defer e.release(p.ID)
	checkCtx, finishBudget, budgetErr := e.verificationBudget(ctx, p, *t)
	if budgetErr != nil {
		return budgetErr
	}
	ctx = checkCtx
	defer func() { resultErr = errors.Join(resultErr, finishBudget()) }()
	run, err := e.startVerification(ctx, p, t)
	if err != nil {
		return err
	}
	files, patch, err := checkedDiff(ctx, p.Policy, t)
	if err != nil {
		run.value["stage"] = "failed"
		run.value["error"] = err.Error()
		return errors.Join(err, run.save())
	}
	if verification.ChangesQltyConfiguration(strings.Split(files, "\n")) {
		message := "changes to Qlty configuration or ignore files invalidate baseline comparison until quality policy is unchanged"
		blocked := verification.Report{Passed: false, Results: []verification.Result{{Name: "qlty-config-comparability", Passed: false, Error: message}}}
		return run.finish(blocked, blocked, errors.New(message))
	}
	return run.checkDiff(p.Policy, files, patch)
}

func (run *verificationRun) checkDiff(p model.Policy, files, patch string) error {
	sum := sha256.Sum256([]byte(patch))
	run.value["diff_hash"] = hex.EncodeToString(sum[:])
	run.value["files"] = strings.Fields(files)
	run.owner = store.ArtifactOwner{Kind: "sessions", ID: run.task.LastAttemptID}
	if run.owner.ID == "" {
		run.owner = store.ArtifactOwner{Kind: "verification", ID: run.id}
	}
	artifact, err := run.engine.Store.CaptureResource(run.ctx, run.owner, "reviewed_patch", "text/x-diff", []byte(patch), store.CaptureOptions{Limit: store.PatchPayloadLimit})
	if err != nil {
		return fmt.Errorf(persistenceErrorFormat, store.ErrPersistence, err)
	}
	run.value["patch_artifact"] = artifact.ID
	risk, checks := verification.Select(p, strings.Split(files, "\n"), patch)
	run.task.Risk = risk
	run.value["risk"] = risk
	checks = structuredChecks(checks)
	policyHash := evidenceDigest(p)
	if p.OfflineDockerImage != "" {
		policyHash = run.task.PlanDocument.PolicyHash
	}
	baseline, err := run.engine.qualityBaseline(run.ctx, model.Project{ID: run.task.ProjectID, Path: run.task.Worktree, Policy: p, PolicyHash: policyHash}, *run.task, checks)
	run.value["baseline"] = baseline
	if err != nil {
		blocked := verification.Report{Results: []verification.Result{}}
		return run.finish(blocked, blocked, fmt.Errorf("prepare verification baseline: %w", err))
	}
	if run.task.IdeaID == "" {
		checks = append(checks, model.Check{Name: "diff", Command: []string{"git", "diff", "--check", run.task.Base + "...HEAD"}}, model.Check{Name: "tracked-files-clean", Command: []string{"git", "diff", "--exit-code"}}, model.Check{Name: "index-clean", Command: []string{"git", "diff", "--cached", "--exit-code"}})
	}
	stored := verification.Report{Passed: false, Results: []verification.Result{}}
	report, observeErr := run.runChecks(p, checks, nil)
	if observeErr == nil {
		report = verification.CompareBaselineForChecks(baseline, report, checks)
	}
	for _, result := range report.Results {
		if err := run.captureResult(&stored, result); err != nil {
			return err
		}
	}
	return run.finish(stored, report, observeErr)
}

func (run *verificationRun) captureResult(stored *verification.Report, result verification.Result) error {
	if result.ReusedFrom != "" && result.OutputArtifact != "" {
		stored.Results = append(stored.Results, result)
		run.value["report"] = *stored
		return run.save()
	}
	artifact, err := run.engine.Store.CaptureResource(context.WithoutCancel(run.ctx), run.owner, "check:"+result.Name, "text/plain", []byte(result.Output), store.CaptureOptions{Limit: store.MessagePayloadLimit})
	if err != nil {
		return fmt.Errorf(persistenceErrorFormat, store.ErrPersistence, err)
	}
	result.OutputArtifact = artifact.ID
	result.Output = verificationOutputPreview(result.Output)
	result.Truncated = result.Truncated || artifact.Truncated
	stored.Results = append(stored.Results, result)
	run.value["report"] = *stored
	return run.save()
}

func verificationOutputPreview(output string) string {
	return string(store.Prefix([]byte(output), 4096))
}

func (run *verificationRun) finish(stored, report verification.Report, observeErr error) error {
	stored.Passed = report.Passed && observeErr == nil
	run.value["report"] = stored
	run.value["stage"] = "complete"
	if !report.Passed || observeErr != nil {
		run.value["stage"] = "failed"
	}
	run.value["finished_at"] = time.Now().UTC().Format(time.RFC3339Nano)
	if observeErr != nil {
		run.value["error"] = observeErr.Error()
	}
	after, headErr := github.Run(run.ctx, run.task.Worktree, "git", "rev-parse", "HEAD")
	if headErr != nil || after != run.head {
		stored.Passed = false
		report.Passed = false
		run.value["report"] = stored
		run.value["stage"] = "failed"
		if headErr != nil {
			observeErr = errors.Join(observeErr, headErr)
		} else {
			observeErr = errors.Join(observeErr, errors.New("checks changed verified commit"))
		}
		run.value["error"] = observeErr.Error()
	}
	if err := run.save(); err != nil {
		return err
	}
	if observeErr != nil {
		return observeErr
	}
	return run.handoff(report)
}

func (run *verificationRun) handoff(report verification.Report) error {
	run.task.Handoff.FailingTests = nil
	run.task.Handoff.AutofixProposals = nil
	for _, result := range report.Results {
		if result.Autofix != nil && result.AutofixArtifact != "" {
			run.task.Handoff.AutofixProposals = append(run.task.Handoff.AutofixProposals, model.AutofixHandoff{ArtifactID: result.AutofixArtifact, VerificationID: run.id, CheckID: result.Name, CandidateCommit: result.Autofix.CandidateCommit, CandidateTree: result.Autofix.CandidateTree, SHA256: result.Autofix.SHA256, PlanVersion: run.task.PlanVersion})
		}
		if !result.Passed {
			run.task.Handoff.FailingTests = append(run.task.Handoff.FailingTests, result.Name+": "+string(store.Prefix([]byte(result.Output), 4096))+" "+result.Error)
		}
	}
	if !report.Passed {
		return errors.New(strings.Join(run.task.Handoff.FailingTests, "\n"))
	}
	return nil
}

// progress measures check/blocker/criteria outcomes; patch churn alone never resets recovery.
func (e *Engine) progress(ctx context.Context, t *model.ExecutionPlan) error {
	change, err := e.collectProgress(ctx, t, nil)
	if err != nil {
		return err
	}
	return e.Store.Write(ctx, []store.Change{change}, nil)
}

func (e *Engine) collectProgress(ctx context.Context, t *model.ExecutionPlan, review *model.Review) (store.Change, error) {
	diff, err := github.Run(ctx, t.Worktree, "git", "diff", t.Base)
	if err != nil {
		return store.Change{}, err
	}
	sum := sha256.Sum256([]byte(diff))
	fingerprint := hex.EncodeToString(sum[:])
	t.Fingerprint = fingerprint
	improved, change, err := e.measuredProgress(ctx, t, review)
	if err != nil {
		return store.Change{}, err
	}
	if improved {
		t.UnchangedFailures = 0
		t.Recoveries = 0
	} else {
		t.UnchangedFailures++
	}
	if t.UnchangedFailures >= 5 {
		t.UnchangedFailures = 0
		t.Recoveries++
		t.Handoff.NextAction = "recover with new context or another provider"
	}
	return change, nil
}

func checkedDiff(ctx context.Context, p model.Policy, t *model.ExecutionPlan) (string, string, error) {
	revisionRange := t.Base + "...HEAD"
	files, err := github.Run(ctx, t.Worktree, "git", "diff", "--name-only", revisionRange)
	if err != nil {
		return "", "", err
	}
	for _, file := range strings.Split(files, "\n") {
		if file != "" && !policy.AllowedPath(p, file) {
			return "", "", fmt.Errorf("scope check failed: %s", file)
		}
	}
	patch, err := github.Run(ctx, t.Worktree, "git", "diff", revisionRange)
	if err != nil {
		return "", "", err
	}
	return files, patch, nil
}
