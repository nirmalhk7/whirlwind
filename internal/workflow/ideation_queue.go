package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"sort"
	"time"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

func (e *Engine) dispatchQueuedIdeation(ctx context.Context) {
	records, err := e.Store.List(ctx, "operations")
	if err != nil {
		return
	}
	sort.SliceStable(records, func(i, j int) bool { return roleQueueRowBefore(records[i], records[j]) })
	projects := make(map[string]bool)
	for _, record := range records {
		op, err := store.Decode[model.Operation](record)
		if err != nil || op.Kind != "ideation" || op.Stage != "queued" || !isScheduledIdeation(op) {
			continue
		}
		if projects[op.Subject] {
			continue
		}
		projects[op.Subject] = true
		if input, ok := op.Input.(map[string]any); ok {
			if retry, _ := input["eligible_at"].(string); retry != "" {
				next, _ := time.Parse(time.RFC3339Nano, retry)
				if time.Now().Before(next) {
					continue
				}
			}
		}
		project, err := e.dispatchProject(ctx, op.Subject)
		if err != nil || project.Status == "draft" {
			continue
		}
		if err := e.Store.CheckIdeationDraftLimit(ctx, project.ID); err != nil {
			continue
		}
		key := "operation:" + record.ID
		lease, err := e.Store.Claim(ctx, key, e.owner, time.Minute)
		if err != nil {
			continue
		}
		e.background.Go(func() {
			defer func() { _ = e.Store.Release(context.Background(), key, e.owner, lease.Fence) }()
			if err := e.runQueuedIdeation(ctx, project, record, key, lease.Fence); err != nil && !errors.Is(err, store.ErrConflict) {
				log.Printf("ideation run %s: %v", record.ID, err)
			}
		})
	}
}

func (e *Engine) runQueuedIdeation(ctx context.Context, project model.Project, record model.Record, key string, fence int64) error {
	ctx = store.WithLeaseFence(ctx, key, store.Lease{Owner: e.owner, Fence: fence})
	op, err := e.loadQueuedIdeation(ctx, record)
	if err != nil {
		return err
	}
	var guards []store.Change
	registration, err := e.registrationIdeation(ctx, record.ID, op)
	if err != nil {
		return err
	}
	if registration {
		marked := op.RecordRegistrationIdeationTrigger()
		admission, err := e.onboardingIdeationAdmission(ctx, project.ID)
		if err != nil {
			return err
		}
		project, guards = admission.project, admission.guards
		if admission.hold != "" {
			if op.Error == admission.hold && !marked {
				return nil
			}
			op.Error = admission.hold
			changes := append(guards, store.Change{Kind: "operations", ID: record.ID, Value: op, Expected: record.Version})
			return e.Store.Write(store.WithoutSettingsSource(ctx), changes, nil)
		}
	}
	op.Stage, op.Owner, op.Error, op.FinishedAt = "running", e.owner, "", ""
	if op.StartedAt == "" {
		op.StartedAt = time.Now().UTC().Format(time.RFC3339Nano)
	}
	changes := append(guards, store.Change{Kind: "operations", ID: record.ID, Value: op, Expected: record.Version})
	if err := e.Store.Write(store.WithoutSettingsSource(ctx), changes, nil); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	e.renewLease(ctx, cancel, key, fence, nil)
	input, _ := json.Marshal(op.Input)
	var request struct {
		Slot  string `json:"slot"`
		Day   string `json:"day"`
		Fresh bool   `json:"fresh"`
	}
	if err := json.Unmarshal(input, &request); err != nil {
		return err
	}
	if request.Day == "" {
		request.Day = time.Now().UTC().Format("2006-01-02")
	}
	if slot, err := time.Parse(time.RFC3339, request.Slot); err == nil {
		ctx = context.WithValue(ctx, ideationScheduleSlotKey{}, slot)
	}
	failure := e.Ideate(WithFreshDiscovery(WithOperation(ctx, record.ID), request.Fresh), project, request.Day)
	return e.finishQueuedIdeation(ctx, record.ID, failure)
}

func (e *Engine) loadQueuedIdeation(ctx context.Context, record model.Record) (model.Operation, error) {
	current, err := e.Store.Get(ctx, "operations", record.ID)
	if err != nil {
		return model.Operation{}, err
	}
	if current.Version != record.Version {
		return model.Operation{}, store.ErrConflict
	}
	op, err := store.Decode[model.Operation](current)
	if err != nil {
		return model.Operation{}, err
	}
	if op.Stage != "queued" {
		return model.Operation{}, store.ErrConflict
	}
	return op, nil
}

func (e *Engine) finishQueuedIdeation(ctx context.Context, id string, failure error) error {
	latest, err := e.Store.Get(context.WithoutCancel(ctx), "operations", id)
	if err != nil {
		return err
	}
	op, err := store.Decode[model.Operation](latest)
	if err != nil {
		return err
	}
	if op.Owner != e.owner || op.Stage != "running" {
		return store.ErrConflict
	}
	op.Stage, op.Error, op.FailureKind = "complete", "", ""
	if failure != nil {
		op.Stage, op.Error = "failed", failure.Error()
		if errors.Is(failure, errIncompleteIdeation) {
			op.Stage = "complete"
			op.FailureKind = model.IdeationNoQualifyingDirection
		}
		var accepted int
		if err := e.Store.DB.QueryRowContext(context.WithoutCancel(ctx), "SELECT count(*) FROM ideas WHERE run_id=?", id).Scan(&accepted); err != nil {
			return err
		} else if accepted > 0 {
			op.Stage = "partial"
		}
		if errors.Is(failure, store.ErrLeased) || (errors.Is(failure, store.ErrIdeationDraftLimit) && accepted == 0) {
			op.Stage, op.Error = "queued", ""
		}
		var wait *AdmissionWait
		if errors.As(failure, &wait) && accepted == 0 {
			op.Stage = "queued"
			if input, ok := op.Input.(map[string]any); ok {
				next := wait.NextCheck
				if next.Before(time.Now().Add(time.Second)) {
					next = time.Now().Add(time.Minute)
				}
				input["eligible_at"] = next.UTC().Format(time.RFC3339Nano)
			}
		}
		if errors.Is(failure, ErrHumanDecisionPending) {
			op.Stage = "paused"
		}
	}
	if op.Stage != "queued" {
		op.FinishedAt = time.Now().UTC().Format(time.RFC3339Nano)
	}
	return e.Store.Put(context.WithoutCancel(ctx), "operations", id, op, latest.Version)
}
