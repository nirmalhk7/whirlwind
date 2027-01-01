package workflow

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	ctxengine "whirlwind/internal/context"
	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

// jsonText serializes internal context to JSON text for agent prompts, ignoring marshal errors.
func jsonText(v any) string { b, _ := json.Marshal(v); return string(b) }

// latestReview returns the most recently updated review payload for a task and plan version, or an empty JSON array.
func (e *Engine) latestReview(ctx context.Context, id string) (string, error) {
	data, err := e.Store.LatestPlanReview(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return "[]", nil
	}
	if err != nil {
		return "", fmt.Errorf("load prior review: %w", err)
	}
	var review *model.Review
	if err := json.Unmarshal(data, &review); err != nil {
		return "", fmt.Errorf("decode prior review: %w", err)
	}
	if review == nil {
		return "", errors.New("prior review is null")
	}
	return string(data), nil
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
