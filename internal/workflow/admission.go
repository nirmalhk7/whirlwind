package workflow

import (
	"context"
	"errors"
	"time"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

type AdmissionWait struct {
	Cause                              error
	Kind, Reason, Provider, Pool, Role string
	NextCheck                          time.Time
}

func (w *AdmissionWait) Error() string { return w.Reason }
func (w *AdmissionWait) Unwrap() error { return w.Cause }

func (a *agentRun) reserveAttempt(chosen model.Provider, id string) (model.BudgetReservation, error) {
	settings, err := a.dispatchSettings(a.ctx)
	if err != nil {
		return model.BudgetReservation{}, err
	}
	if settings.Stopped {
		return model.BudgetReservation{}, ErrRunnersStopped
	}
	if a.timeLimitedPreparation() {
		limit := settings.preparationPoolLimit(providerPool(chosen))
		if limit <= 0 {
			return model.BudgetReservation{}, nil
		}
		r := a.attemptReservation(chosen, id, limit)
		r.Kind = model.PreparationCapacityReservation
		return a.saveAttemptReservation(r, a.Store.ReservePreparationCapacity(a.ctx, r))
	}
	b, err := a.budgetPolicyWithSettings(settings.Admission)
	if err != nil {
		return model.BudgetReservation{}, err
	}
	reserve, err := a.quotaAdmissionWithSettings(chosen, settings.Admission)
	if err != nil {
		return model.BudgetReservation{}, err
	}
	return a.persistAttemptReservation(chosen, id, settings.poolConcurrency(reserve), b)
}

func (a *agentRun) persistAttemptReservation(chosen model.Provider, id string, concurrency int, b model.BudgetPolicy) (model.BudgetReservation, error) {
	r := a.attemptReservation(chosen, id, concurrency)
	r.RuntimeSeconds = a.project.Policy.RunTimeoutSeconds
	if a.input.Role == "code" {
		r.RuntimeSeconds = min(r.RuntimeSeconds, int(a.attemptTimeoutLimit()/time.Second))
	}
	return a.saveAttemptReservation(r, a.Store.ReserveBudget(a.ctx, r, b))
}

func (a *agentRun) attemptReservation(chosen model.Provider, id string, concurrency int) model.BudgetReservation {
	return model.BudgetReservation{
		AttemptID: id, TaskID: a.task.ID, ProjectID: a.project.ID, Owner: a.owner,
		OperationID: a.input.OperationID, Stage: a.task.Stage, PlanVersion: a.task.PlanVersion,
		Role: a.input.Role, Purpose: a.input.Purpose, UnitID: a.input.UnitID,
		Provider: chosen.ID, Model: a.input.Model, Pool: providerPool(chosen),
		PoolConcurrency: concurrency,
	}
}

func (a *agentRun) saveAttemptReservation(r model.BudgetReservation, err error) (model.BudgetReservation, error) {
	if errors.Is(err, store.ErrPoolBusy) {
		return r, &AdmissionWait{Kind: "capacity", Reason: "Waiting for quota pool capacity", Provider: r.Provider, Pool: r.Pool, Role: r.Role, NextCheck: time.Now().Add(2 * time.Second)}
	} else if err != nil {
		return r, err
	}
	record, err := a.Store.Get(a.ctx, "budget_reservations", r.AttemptID)
	if err != nil {
		return r, err
	}
	return store.Decode[model.BudgetReservation](record)
}

// activeBudgetContext limits the attempt to its persisted share of remaining active runtime.
func (a *agentAttempt) activeBudgetContext(ctx context.Context) (context.Context, context.CancelFunc, error) {
	deadline, err := attemptDeadline(a.state)
	if err != nil {
		return nil, nil, err
	}
	deadlineContext, deadlineCancel := context.WithDeadline(ctx, deadline)
	if a.timeLimitedPreparation() {
		return deadlineContext, deadlineCancel, nil
	}
	record, err := a.Store.Get(deadlineContext, "budget_reservations", a.id)
	if err != nil {
		deadlineCancel()
		return nil, nil, err
	}
	r, err := store.Decode[model.BudgetReservation](record)
	if err != nil {
		deadlineCancel()
		return nil, nil, err
	}
	allowance := time.Duration(r.RuntimeSeconds) * time.Second
	if untilDeadline := time.Until(deadline); allowance > untilDeadline {
		allowance = untilDeadline
	}
	if allowance <= 0 {
		deadlineCancel()
		return nil, nil, context.DeadlineExceeded
	}
	run, clock := newRuntimeBudget(deadlineContext, allowance)
	a.budgetClock = clock
	return run, func() { clock.stop(); deadlineCancel() }, nil
}
