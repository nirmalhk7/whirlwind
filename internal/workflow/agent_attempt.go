package workflow

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"whirlwind/internal/model"
	"whirlwind/internal/provider"
	"whirlwind/internal/store"
)

var errAttemptDeadline = errors.New("provider attempt reached its wall-clock deadline")

type agentAttempt struct {
	*agentRun
	chosen             model.Provider
	id                 string
	state              model.Attempt
	mu                 sync.Mutex
	checkMu            sync.Mutex
	eventErr           error
	codingTestBaseline string
	cancel             context.CancelFunc
	budgetClock        *runtimeBudget
	adapterInvoked     bool
}

func (a *agentAttempt) execute() (provider.Output, error) {
	a.mu.Lock()
	priorErr := a.eventErr
	a.mu.Unlock()
	if priorErr != nil {
		return provider.Output{}, priorErr
	}
	ctx, cancel, budgetErr := a.activeBudgetContext(a.ctx)
	if budgetErr != nil {
		if attemptDeadlineExpired(a.state, budgetErr) {
			a.state.ProcessState = "deadline_before_adapter"
			return a.finishExecution(provider.Output{}, budgetErr, persistedAttemptStart(a.state))
		}
		return provider.Output{}, budgetErr
	}
	a.mu.Lock()
	a.cancel = cancel
	a.mu.Unlock()
	defer cancel()
	if err := a.recheckProjectBeforeAdapter(ctx); err != nil {
		return a.finishExecution(provider.Output{}, err, persistedAttemptStart(a.state))
	}
	if err := a.updateProcessState(ctx, "adapter_running"); err != nil {
		return provider.Output{}, a.persistenceError(err)
	}
	hooks := a.executionHooks()
	input := a.input
	input.Prompt += a.codingSkillPrompt
	if a.codingTestBaseline != "" {
		input.Prompt += "\n\n" + a.codingTestBaseline
	}
	input.SelectedIntegrationScopes = nil
	if input.DiscoverConnected {
		input.Prompt += "\nScope overrides for this provider only (unlisted connected sources remain discoverable):\n" + jsonText(input.IntegrationScopes)
	}
	input.Policy = a.adapterPolicy()
	if input.Role == "code" {
		if err := a.codingPhase("coding"); err != nil {
			return a.finishExecution(provider.Output{}, err, persistedAttemptStart(a.state))
		}
		input.Policy.CodingHooks = nil
		input.AgentHooks = model.AgentHookChecks{}
	}
	stopHeartbeat := a.startWorkerHeartbeat(ctx)
	started := time.Now()
	a.adapterInvoked = true
	output, err := a.Adapter(provider.ExecutionProvider(a.chosen, input.Thinking)).Run(ctx, input, hooks)
	stopHeartbeat()
	processCtx, processCancel := context.WithTimeout(context.Background(), 5*time.Second)
	processErr := a.updateProcessState(processCtx, "adapter_exited")
	processCancel()
	if processErr != nil {
		err = errors.Join(err, processErr)
	}
	if isolationErr := a.reconcileOwnedRuntime(); isolationErr != nil {
		err = errors.Join(err, isolationErr)
	}
	if err == nil && ctx.Err() != nil {
		err = ctx.Err()
	}
	return a.finishExecution(output, err, started)
}

func persistedAttemptStart(state model.Attempt) time.Time {
	started, err := time.Parse(time.RFC3339Nano, state.StartedAt)
	if err == nil {
		return started
	}
	return time.Now()
}

func (a *agentAttempt) executionHooks() provider.Hooks {
	hooks := provider.Hooks{Questions: a.questions, Event: a.event, Permission: a.permission, RunCheck: a.checkHook()}
	if a.input.Role == "code" {
		hooks.SaveCodingQlty = a.saveCodingQlty
		if a.browserPreview != nil {
			hooks.BrowserPreview = a.runBrowserPreview
		}
	}
	if a.input.Role == "finalizer" && a.input.Purpose == "local_finalization" {
		hooks.FinalizeDelivery = a.finalizeDelivery
	}
	if a.budgetClock != nil {
		hooks.Questions = a.pausedQuestions
		hooks.Permission = a.pausedPermission
	}
	if a.input.Role != "plan" {
		hooks.Questions = func(context.Context, []model.Question) (map[string]string, error) {
			return nil, errors.New("only Planner may ask the operator questions")
		}
	}
	if a.input.Purpose == "provider_test" {
		hooks.Permission = nil
		hooks.Questions = nil
		hooks.RunCheck = nil
	}
	return hooks
}

func (a *agentAttempt) pausedQuestions(ctx context.Context, questions []model.Question) (map[string]string, error) {
	resume := a.budgetClock.pause()
	defer resume()
	return a.questions(ctx, questions)
}

func (a *agentAttempt) pausedPermission(ctx context.Context, permission provider.Permission) (bool, error) {
	resume := a.budgetClock.pause()
	defer resume()
	return a.permission(ctx, permission)
}

func (a *agentAttempt) finishExecution(output provider.Output, err error, started time.Time) (provider.Output, error) {
	err = attemptResultError(a, output, err)
	output.AttemptID = a.id
	a.mu.Lock()
	err = errors.Join(err, a.eventErr)
	a.mu.Unlock()
	if finishErr := a.finish(output, err, started); finishErr != nil {
		return output, errors.Join(err, fmt.Errorf("%w: %v", store.ErrPersistence, finishErr))
	}
	return output, err
}

func attemptResultError(attempt *agentAttempt, output provider.Output, err error) error {
	if activeRuntimeExceeded(attempt) {
		return fmt.Errorf("%w: active runtime ceiling reached", store.ErrBudgetExceeded)
	}
	budgetReachedAttemptDeadline := errors.Is(err, context.Canceled) && attempt.budgetClock != nil && attempt.budgetClock.exhausted() && attemptDeadlineNear(attempt.state)
	if budgetReachedAttemptDeadline {
		err = errors.Join(context.DeadlineExceeded, err)
	}
	if attempt.ctx.Err() == nil && (budgetReachedAttemptDeadline || attemptDeadlineExpired(attempt.state, err)) {
		return fmt.Errorf("%w: inspect provider activity and process diagnostics before retrying: %w", errAttemptDeadline, err)
	}
	if providerTestReplyMissing(attempt, output, err) {
		return errors.New("provider completed without a reply; check agent setup and retry")
	}
	if err == nil {
		if validationErr := validateRoleOutput(attempt.input.Role, attempt.input.Purpose, output.Text); validationErr != nil {
			return fmt.Errorf("%w: %w", ErrMalformedRoleOutput, validationErr)
		}
	}
	return err
}

func activeRuntimeExceeded(attempt *agentAttempt) bool {
	if attempt.budgetClock == nil || !attempt.budgetClock.exhausted() || attempt.ctx.Err() != nil {
		return false
	}
	if attemptDeadlineNear(attempt.state) {
		return false
	}
	return true
}

func attemptDeadlineNear(state model.Attempt) bool {
	deadline, err := attemptDeadline(state)
	return err == nil && time.Until(deadline) <= 50*time.Millisecond
}

func providerTestReplyMissing(attempt *agentAttempt, output provider.Output, err error) bool {
	return attempt.input.Purpose == "provider_test" && err == nil && strings.TrimSpace(output.Text) == ""
}
func (a *agentAttempt) finish(output provider.Output, runErr error, started time.Time) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	a.mu.Lock()
	defer a.mu.Unlock()
	record, err := a.Store.Get(ctx, "sessions", a.id)
	if err != nil {
		return err
	}
	current, err := store.Decode[model.Attempt](record)
	if err != nil {
		return err
	}
	if !sameRuntimeOwner(current, a.state) || !runtimeLeaseActive(current, time.Now().UTC()) {
		return store.ErrConflict
	}
	final, err := a.Store.Capture(ctx, a.id, "final_output", "text/plain", []byte(output.Text), store.MessagePayloadLimit, false)
	if err != nil {
		return err
	}
	activeElapsed := a.updateFinalState(output, runErr, started, final.ID)
	if output.Usage == nil {
		output.Usage = a.state.Usage
	}
	a.state.Usage = output.Usage
	metric := a.finalMetric(output, started, runErr)
	if a.state.Status == model.AttemptAwaitingPlanPublication {
		metric["success"] = nil
		metric["awaiting_plan_publication"] = true
	}
	entry := a.finalUsageEntry(output, activeElapsed)
	changes := []store.Change{{Kind: "sessions", ID: a.id, Value: a.state, Expected: record.Version}, {Kind: "metrics", ID: a.id, Value: metric}}
	recoveryChange, err := a.finishedAttemptRecovery(ctx, runErr)
	if err != nil {
		return err
	}
	return a.Store.CompleteUsage(ctx, entry, append(changes, recoveryChange))
}

func (a *agentAttempt) finishedAttemptRecovery(ctx context.Context, runErr error) (store.Change, error) {
	recoveryStatus, retryAt := "complete", ""
	failureKind := ""
	if runErr != nil {
		recoveryStatus = "failed"
		kind := provider.ClassifyFailure(runErr)
		if (errors.Is(runErr, ErrRuntimeHealthLost) || errors.Is(runErr, ErrMalformedRoleOutput) && a.input.Role == "ideate" && a.input.Purpose == "generation") && a.ctx.Err() == nil {
			classified, classificationErr := a.failureKind(runErr)
			if classificationErr != nil {
				return store.Change{}, classificationErr
			}
			kind = classified
		}
		failureKind = string(kind)
		if errors.Is(runErr, ErrHumanDecisionPending) {
			recoveryStatus = "paused"
			failureKind = "human_decision_pending"
		} else if errors.Is(runErr, errAttemptDeadline) {
			failureKind = "attempt_deadline"
		} else if retryableEpisodeFailure(model.RecoveryEpisode{FailureKind: failureKind, Error: runErr.Error()}) && a.state.RestartCount < 3 {
			retryAt = retryDeadline(a.state.RestartCount + 1).Format(time.RFC3339Nano)
		}
	}
	return a.recoveryEpisodeChange(ctx, recoveryStatus, failureKind, retryAt)
}

func (a *agentAttempt) updateFinalState(output provider.Output, runErr error, started time.Time, artifactID string) int64 {
	if output.SessionID != "" {
		a.state.SessionID = output.SessionID
	}
	a.state.Finished = true
	a.state.Status = "complete"
	a.state.OutputArtifact = artifactID
	a.state.Summary = string(store.Prefix([]byte(output.Text), 4096))
	a.state.FinishedAt = time.Now().UTC().Format(time.RFC3339Nano)
	elapsed := time.Since(started).Milliseconds()
	activeElapsed := elapsed
	if a.budgetClock != nil {
		a.budgetClock.stop()
		activeElapsed = a.budgetClock.elapsed().Milliseconds()
	}
	a.state.ElapsedMS = &elapsed
	success := runErr == nil
	a.state.Success = &success
	if success && a.state.IdeaID != "" && a.input.Purpose == "idea_planning" {
		a.state.Status, a.state.Success = model.AttemptAwaitingPlanPublication, nil
	}
	if output.ResolvedModel != "" {
		a.state.ResolvedModel = output.ResolvedModel
	}
	if output.EffectiveThinking != nil {
		a.state.EffectiveThinking = output.EffectiveThinking
	}
	if runErr != nil {
		a.state.Error = runErr.Error()
		a.state.Status = "failed"
		if errors.Is(runErr, ErrHumanDecisionPending) {
			a.state.Status = "paused"
		} else if callerCancelled(a.ctx, runErr) {
			a.state.Status = "cancelled"
		}
	}
	return activeElapsed
}

func callerCancelled(ctx context.Context, err error) bool {
	return ctx != nil && !errors.Is(err, store.ErrPersistence) && errors.Is(ctx.Err(), context.Canceled)
}

func (a *agentAttempt) finalMetric(output provider.Output, started time.Time, runErr error) map[string]any {
	tokens, cost := output.Tokens, output.Cost
	if output.Usage != nil && output.Usage.Scope == "session" {
		tokens = nil
		cost = nil
	}
	return map[string]any{"attempt_id": a.id, "project_id": a.project.ID, "plan_id": a.task.ID, "unit_id": a.input.UnitID, "operation_id": a.input.OperationID, "role": a.input.Role, "provider": a.chosen.ID, "model": a.input.Model, "resolved_model": output.ResolvedModel, "tokens": tokens, "cost": cost, "usage": output.Usage, "elapsed_ms": time.Since(started).Milliseconds(), "success": runErr == nil, "review_attempts": a.task.ReviewPasses, "category": a.index.Category(), "risk": a.task.Risk}
}

func (a *agentAttempt) finalUsageEntry(output provider.Output, activeElapsed int64) model.UsageEntry {
	session := output.SessionID
	if session == "" && (a.state.SessionID != a.state.RequestedSessionID || (a.state.Resumed != nil && *a.state.Resumed)) {
		session = a.state.SessionID
	}
	entry := a.usageEntry(session, output.ResolvedModel, output.Usage)
	entry.ElapsedMS = activeElapsed
	if entry.Usage == nil && (output.Tokens != nil || output.Cost != nil) {
		entry.Usage = &model.Usage{Scope: "attempt", TotalTokens: output.Tokens, Cost: output.Cost}
	}
	return entry
}

func (a *agentAttempt) usageEntry(session, resolvedModel string, usage *model.Usage) model.UsageEntry {
	entry := model.UsageEntry{Transport: a.state.Transport, ExecutionProfile: a.state.ExecutionProfile, PlanVersion: a.task.PlanVersion, AttemptID: a.id, TaskID: a.task.ID, ProjectID: a.project.ID, OperationID: a.input.OperationID, Stage: a.task.Stage, Purpose: a.input.Purpose, UnitID: a.input.UnitID, Provider: a.chosen.ID, Model: resolvedModel, Role: a.input.Role, SessionID: session, Usage: usage}
	if session != "" && session == a.state.RequestedSessionID && (a.state.Resumed == nil || *a.state.Resumed) {
		entry.Resumed = true
		entry.ResumedFromAttemptID = a.state.ResumedFromAttemptID
	}
	if entry.Model == "" {
		entry.Model = a.input.Model
	}
	return entry
}
