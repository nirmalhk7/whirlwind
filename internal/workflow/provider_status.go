package workflow

import (
	"context"
	"encoding/json"
	"path/filepath"
	"sync"
	"time"

	"whirlwind/internal/model"
	"whirlwind/internal/process"
	"whirlwind/internal/provider"
	"whirlwind/internal/store"
)

type providerStatusCache struct {
	mu      sync.Mutex
	key     string
	expires time.Time
	value   model.ProviderStatuses
}

// ProviderStatuses shares bounded connection checks across Settings tabs. Configuration
// changes and the stop flag invalidate cached results immediately.
func (e *Engine) ProviderStatuses(ctx context.Context) (model.ProviderStatuses, error) {
	e.providerStatuses.mu.Lock()
	defer e.providerStatuses.mu.Unlock()
	settings := e.settings(ctx)
	records, err := e.Store.List(ctx, "providers")
	if err != nil {
		return model.ProviderStatuses{}, err
	}
	if settings.ProviderStatusCheckSeconds < 1 {
		settings.ProviderStatusCheckSeconds = model.DefaultProviderStatusCheckSeconds
	}
	encoded, _ := json.Marshal(struct {
		Records  []model.Record
		Stopped  bool
		Interval int
	}{records, settings.Stopped, settings.ProviderStatusCheckSeconds})
	key := string(encoded)
	cache := &e.providerStatuses
	if cache.key == key && time.Now().Before(cache.expires) {
		return cache.value, nil
	}
	result := model.ProviderStatuses{Providers: make([]model.ProviderStatus, len(records)), IntervalSeconds: settings.ProviderStatusCheckSeconds, Stopped: settings.Stopped}
	providers, err := decodeStatusProviders(records)
	if err != nil {
		return result, err
	}
	var checks sync.WaitGroup
	for i, p := range providers {
		checks.Go(func() { result.Providers[i] = e.checkProviderStatus(ctx, p, settings.Stopped) })
	}
	checks.Wait()
	if err := ctx.Err(); err != nil {
		return result, err
	}
	return e.publishProviderStatuses(ctx, settings.Stopped, key, result)
}

func decodeStatusProviders(records []model.Record) ([]model.Provider, error) {
	providers := make([]model.Provider, len(records))
	for i, record := range records {
		p, err := store.Decode[model.Provider](record)
		if err != nil {
			return nil, err
		}
		providers[i] = p
	}
	return providers, nil
}

func (e *Engine) publishProviderStatuses(ctx context.Context, stopped bool, key string, result model.ProviderStatuses) (model.ProviderStatuses, error) {
	cache := &e.providerStatuses
	if latestStopped := e.settings(ctx).Stopped; latestStopped != stopped {
		cache.key = ""
		result.Stopped = latestStopped
		if !latestStopped {
			return result, nil
		}
		for i := range result.Providers {
			if result.Providers[i].Status != "unavailable" {
				result.Providers[i].Status = "paused"
				result.Providers[i].Detail = "Connection checks paused while runners are stopped."
			}
		}
		return result, nil
	}
	cache.key, cache.value, cache.expires = key, result, time.Now().Add(time.Duration(result.IntervalSeconds)*time.Second)
	return result, nil
}

func (e *Engine) checkProviderStatus(parent context.Context, p model.Provider, stopped bool) model.ProviderStatus {
	status := model.ProviderStatus{QuotaPool: providerPool(p), QuotaSnapshot: p.QuotaSnapshot, ID: p.ID, Name: p.Name, Kind: p.Kind, CheckedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	e.populateQuotaStatus(parent, &status)
	if !provider.Available(p) {
		status.Status, status.Detail = "unavailable", providerUnavailableDetail(p)
		return status
	}
	if stopped {
		status.Status = "paused"
		status.Detail = "Command installed. Connection checks paused while runners are stopped."
		return status
	}
	return e.runProviderStatusCheck(parent, p, status)
}

func (e *Engine) populateQuotaStatus(ctx context.Context, status *model.ProviderStatus) {
	if record, err := e.Store.Get(ctx, "quota_snapshots", status.QuotaPool); err == nil {
		snapshot, decodeErr := store.Decode[model.QuotaSnapshot](record)
		if decodeErr == nil && (status.QuotaSnapshot == nil || snapshot.ObservedAt > status.QuotaSnapshot.ObservedAt) {
			status.QuotaSnapshot = &snapshot
		}
	}
	settings := e.settings(ctx).Admission
	reserve, configured := settings.Pools[status.QuotaPool]
	if !configured {
		reserve, configured = settings.Pools["*"]
	}
	if configured && status.QuotaSnapshot != nil {
		observed, err := time.Parse(time.RFC3339Nano, status.QuotaSnapshot.ObservedAt)
		fresh := err == nil && time.Since(observed) >= 0 && time.Since(observed) <= time.Duration(reserve.MaxAgeSeconds)*time.Second
		status.QuotaFresh = &fresh
	}
}

func providerUnavailableDetail(provider model.Provider) string {
	if provider.Kind != "unavailable" {
		return "Configured command executable not found."
	}
	if provider.Limitation != "" {
		return provider.Limitation
	}
	return "Supported integration required."
}

func (e *Engine) runProviderStatusCheck(parent context.Context, p model.Provider, status model.ProviderStatus) model.ProviderStatus {
	ctx, release := e.runnerContext(parent)
	defer release()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	capacity := model.Project{ID: "provider-status:" + p.ID}
	status.Status = "failed"
	if err := e.acquire(ctx, capacity); err != nil {
		status.Status = "unknown"
		status.Detail = "Check deferred while waiting for runner capacity."
		return status
	}
	defer e.release(capacity.ID)
	temporary, err := process.NewTemporary("whirlwind-status-")
	if err == nil {
		workspace := temporary.Path
		defer temporary.Remove()
		status.Detail, err = provider.CheckConnectionWithSupervisorDir(ctx, p, workspace, filepath.Join(e.Root, "supervisor", "standalone"))
	}
	if err != nil {
		status.Detail = err.Error()
	} else {
		status.Status = "working"
	}
	status.CheckedAt = time.Now().UTC().Format(time.RFC3339Nano)
	return status
}
