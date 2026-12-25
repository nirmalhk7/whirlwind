package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	ctxengine "whirlwind/internal/context"
	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

// jsonText serializes internal context to JSON text for agent prompts, ignoring marshal errors.
func jsonText(v any) string { b, _ := json.Marshal(v); return string(b) }

// latestReview returns the most recently updated review payload for a task and plan version, or an empty JSON array.
func (e *Engine) latestReview(ctx context.Context, id string) string {
	data, err := e.Store.LatestPlanReview(ctx, id)
	if err != nil {
		return "[]"
	}
	return string(data)
}

// previousReview uses the task's durable review pointer when present. A broken
// pointer must not silently discard outstanding findings.
func (step *taskStep) previousReview() (string, error) {
	id := fmt.Sprintf("%s:%d", step.task.ID, step.task.PlanVersion)
	if step.task.ReviewID == "" {
		return step.latestReview(step.ctx, id), nil
	}
	if !strings.HasPrefix(step.task.ReviewID, id+":") || len(step.task.ReviewID) == len(id)+1 {
		return "", errors.New("active review does not belong to the current plan version")
	}
	record, err := step.Store.Get(step.ctx, "reviews", step.task.ReviewID)
	if err != nil {
		return "", fmt.Errorf("load active review: %w", err)
	}
	var review model.Review
	if err := json.Unmarshal(record.Data, &review); err != nil {
		return "", fmt.Errorf("decode active review: %w", err)
	}
	if review.Provenance == nil || review.Provenance.Task != step.task.ID || review.Provenance.PlanVersion != step.task.PlanVersion || review.Provenance.ReviewID != step.task.ReviewID {
		return "", errors.New("active review provenance does not match the current plan")
	}
	return string(record.Data), nil
}

// index refreshes the project index against its current base commit and persists changed snapshots.
func (e *Engine) index(ctx context.Context, p model.Project) (ctxengine.Index, error) {
	r, err := e.Store.Get(ctx, "indexes", p.ID)
	var old *ctxengine.Index
	if err == nil {
		x, decode := store.Decode[ctxengine.Index](r)
		if decode != nil {
			return x, decode
		}
		old = &x
	} else if !errors.Is(err, store.ErrNotFound) {
		return ctxengine.Index{}, err
	}
	base, err := e.indexRevision(ctx, p)
	if err != nil {
		return ctxengine.Index{}, err
	}
	idx, err := ctxengine.Build(ctx, p.Path, old, base)
	if err != nil {
		return idx, err
	}
	if old == nil || idx.Commit != old.Commit {
		if err = e.Store.Put(ctx, "indexes", p.ID, idx, r.Version); err != nil && !errors.Is(err, store.ErrConflict) {
			return idx, err
		}
	}
	return idx, nil
}

func (e *Engine) indexRevision(ctx context.Context, project model.Project) (string, error) {
	run := operationID(ctx)
	if run == "" {
		return e.base(ctx, project)
	}
	record, err := e.Store.Get(ctx, "operations", run)
	if err != nil {
		return "", err
	}
	operation, err := store.Decode[model.Operation](record)
	if err != nil {
		return "", err
	}
	if operation.Kind != "ideation" {
		return e.base(ctx, project)
	}
	if operation.Subject != project.ID || operation.RepositoryRevision == "" {
		return "", store.ErrConflict
	}
	return operation.RepositoryRevision, nil
}

func (e *Engine) discoveryIndex(ctx context.Context, p model.Project) (ctxengine.Index, error) {
	idx, err := e.index(ctx, p)
	if err != nil {
		return ctxengine.Index{}, err
	}
	return ctxengine.CaptureWorkingTree(ctx, p.Path, idx)
}
