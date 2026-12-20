package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"whirlwind/internal/control"
	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

type taskRecoveryRead struct {
	id       string
	version  int
	online   bool
	recovery model.TaskRecovery
	err      error
}

func (d *Dashboard) inspectTaskRecovery(id string) {
	record, _, ok := d.planRecord(id)
	if !ok {
		return
	}
	online := supervisorOnline(d.snapshot)
	read := &taskRecoveryRead{id: id, version: record.Version, online: online}
	d.taskRecovery = read
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		result, err := d.readTaskRecovery(ctx, id, online)
		d.QueueUpdateDraw(func() {
			if d.taskRecovery != read || d.modal != d.detail || d.planID != id {
				return
			}
			read.recovery, read.err = result, err
			d.selectPlan(d.plans.GetCurrentItem(), "", "", 0)
		})
	}()
}

func (d *Dashboard) refreshOpenTaskRecovery() {
	if !d.taskView || d.modal != d.detail {
		return
	}
	record, plan, ok := d.planRecord(d.planID)
	if !ok || d.checkoutProjectID(plan.ProjectID) != d.projectID {
		return
	}
	d.detail.SetTitle(d.taskDetailsTitle(plan))
	read := d.taskRecovery
	if read == nil || read.id != plan.ID || read.version != record.Version || read.online != supervisorOnline(d.snapshot) {
		d.inspectTaskRecovery(plan.ID)
		d.selectPlan(d.plans.GetCurrentItem(), "", "", 0)
	}
}

func (d *Dashboard) readTaskRecovery(ctx context.Context, id string, online bool) (model.TaskRecovery, error) {
	var result model.TaskRecovery
	if online && d.commands != nil {
		data, err := d.commands(ctx, control.Request{RequestID: store.ID(), Operation: control.TaskRecoveryOperation, PlanID: id})
		if err != nil {
			return result, err
		}
		err = json.Unmarshal(data, &result)
		return result, err
	}
	db, err := store.OpenReadOnly(store.StateDatabasePath(d.dataDirectory))
	if err != nil {
		return result, err
	}
	defer func() { _ = db.Close() }()
	return store.ReadTaskRecovery(ctx, db.DB, id)
}

func (d *Dashboard) writeTaskRecovery(text *strings.Builder, planID string) {
	read := d.taskRecovery
	if !d.taskView || read == nil || read.id != planID {
		return
	}
	record, _, _ := d.planRecord(planID)
	switch {
	case read.err != nil:
		text.WriteString("Recovery details unavailable. Reopen task details to retry.\n\n")
	case read.recovery.PlanID == "":
		text.WriteString("Reading saved recovery details…\n\n")
	case read.recovery.PlanID != planID || read.recovery.RecordVersion != record.Version:
		text.WriteString("Task state changed. Reopen task details to refresh recovery.\n\n")
	default:
		renderTaskRecovery(text, read.recovery)
	}
}

func renderTaskRecovery(text *strings.Builder, view model.TaskRecovery) {
	text.WriteString("Recovery and budget at time of inspection\n")
	if view.Blocker != "" {
		fmt.Fprintf(text, "Current blocker: %s\n", view.Blocker)
	}
	fmt.Fprintf(text, "Next action: %s\n", view.NextAction)
	if view.NextCheckAt != "" {
		fmt.Fprintf(text, "Next scheduled check: %s\n", view.NextCheckAt)
	}
	b := view.Budget
	fmt.Fprintf(text, "Budget source: %s\n", strings.ReplaceAll(b.Source, "_", " "))
	fmt.Fprintf(text, "Tokens: %d known, %d reserved, %d attempts with unknown usage\n", b.KnownTokens, b.ReservedTokens, b.UnknownTokenAttempts)
	fmt.Fprintf(text, "Cost: %g known, %g reserved, %d attempts with unknown cost\n", b.KnownCost, b.ReservedCost, b.UnknownCostAttempts)
	fmt.Fprintf(text, "Uncertain reservations: %d\n", b.UncertainReservations)
	fmt.Fprintf(text, "Remaining tokens: %s | Remaining cost: %s\n",
		recoveryRemainder(b.TokenLimit, b.RemainingTokens), recoveryRemainder(b.CostLimit, b.RemainingCost))
	text.WriteString("Token and cost reservations are admission estimates. Live token and cost limits require provider measurements. Active runtime has a separate limit.\n\n")
}

func recoveryRemainder[T int64 | float64](limit T, remaining *T) string {
	switch {
	case limit <= 0:
		return "no saved limit"
	case remaining == nil:
		return fmt.Sprintf("unknown (limit %v)", limit)
	default:
		return fmt.Sprintf("%v of %v", *remaining, limit)
	}
}
