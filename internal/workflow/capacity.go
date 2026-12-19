package workflow

import (
	"context"
	"encoding/json"
	"time"

	"whirlwind/internal/model"
)

type Settings struct {
	DiskStopGiB                int                          `json:"disk_stop_gib,omitempty"`
	DiskResumeGiB              int                          `json:"disk_resume_gib,omitempty"`
	Admission                  model.AdmissionSettings      `json:"admission,omitempty"`
	QltyTools                  string                       `json:"qlty_tools,omitempty"`
	NpmDependencies            map[string]string            `json:"npm_dependencies,omitempty"`
	CodingSkills               map[string]string            `json:"coding_skills,omitempty"`
	ProjectCodingSkills        map[string]map[string]string `json:"project_coding_skills,omitempty"`
	Playwright                 *PlaywrightSettings          `json:"playwright,omitempty"`
	Stopped                    bool                         `json:"stopped"`
	GlobalSlots                int                          `json:"global_slots"`
	ProjectSlots               int                          `json:"project_slots"`
	ReconciliationSeconds      int                          `json:"reconciliation_seconds"`
	ProviderStatusCheckSeconds int                          `json:"provider_status_check_seconds"`
	Ideation                   IdeationSchedule             `json:"ideation"`
}

// settings loads global worker settings over the default four global slots, two project slots, and five-minute reconciliation interval.
func (e *Engine) settings(ctx context.Context) Settings {
	v := DefaultSettings()
	if r, err := e.Store.Get(ctx, "settings", "global"); err == nil {
		_ = json.Unmarshal(r.Data, &v)
	}
	return v
}

// An explicit pool ceiling protects shared credentials. An unconfigured pool
// must not silently override the worker slots with a single-agent queue.
func (s Settings) poolConcurrency(reserve model.QuotaReserve) int {
	if reserve.MaxConcurrent > 0 {
		return reserve.MaxConcurrent
	}
	return max(1, s.GlobalSlots)
}

func (s Settings) preparationPoolLimit(pool string) int {
	reserve, ok := s.Admission.Pools[pool]
	if !ok {
		reserve = s.Admission.Pools["*"]
	}
	return reserve.MaxConcurrent
}

func (s Settings) workerSlots(p model.Project) (global, project int) {
	global, project = s.GlobalSlots, s.ProjectSlots
	if p.Policy.GlobalSlots > 0 {
		global = min(global, p.Policy.GlobalSlots)
	}
	if p.Policy.ProjectSlots > 0 {
		project = p.Policy.ProjectSlots
	}
	return global, project
}

// acquire waits for both global and per-project execution capacity, or returns on cancellation.
func (e *Engine) acquire(ctx context.Context, p model.Project) error {
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		settings, err := e.dispatchSettings(ctx)
		if err != nil {
			return err
		}
		if settings.Stopped {
			return ErrRunnersStopped
		}
		global, project := settings.workerSlots(p)
		e.mu.Lock()
		total := 0
		for _, n := range e.active {
			total += n
		}
		if total < global && e.active[p.ID] < project {
			e.active[p.ID]++
			e.mu.Unlock()
			return nil
		}
		e.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

// release returns one reserved execution slot to the project capacity pool.
func (e *Engine) release(project string) { e.mu.Lock(); e.active[project]--; e.mu.Unlock() }
