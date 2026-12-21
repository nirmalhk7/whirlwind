package workflow

import (
	"testing"
	"time"

	"whirlwind/internal/model"
	"whirlwind/internal/provider"
	"whirlwind/internal/store"
)

func TestQuotaPollHonorsTimingAndVersionFence(t *testing.T) {
	for _, tc := range []struct {
		name, due, want string
		versionDelta    int
	}{
		{"blank", "", "coding", 0},
		{"malformed", "not-a-date", "coding", 0},
		{"future fractional", time.Now().Add(time.Hour).Format(time.RFC3339Nano), "waiting_quota", 0},
		{"past fractional", time.Now().Add(-time.Hour).Format(time.RFC3339Nano), "coding", 0},
		{"stale version", "", "paused", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, task, _ := testEngine(t)
			ctx := t.Context()
			row, err := e.Store.Get(ctx, "execution_plans", task.ID)
			if err != nil {
				t.Fatal(err)
			}
			task.Stage = "waiting_quota"
			task.Wait = &model.ExecutionPlanWait{Kind: "quota", Provider: "codex", Pool: "codex", Role: "code", ResumeStage: "coding", NextCheckAt: tc.due, PlanVersion: task.PlanVersion + tc.versionDelta}
			if err = e.Store.Put(ctx, "execution_plans", task.ID, task, row.Version); err != nil {
				t.Fatal(err)
			}
			if err = e.Store.Put(ctx, "providers", "codex", model.Provider{ID: "codex", Kind: "codex", Available: true, Quota: "exhausted", Capabilities: []string{"code"}}, 0); err != nil {
				t.Fatal(err)
			}
			e.Adapter = func(model.Provider) provider.Adapter {
				return recoveredQuotaAdapter{quotaReaderAdapter{state: "available"}}
			}
			e.refreshQuotaWaits(ctx)
			row, err = e.Store.Get(ctx, "execution_plans", task.ID)
			if err != nil {
				t.Fatal(err)
			}
			got, err := store.Decode[model.ExecutionPlan](row)
			if err != nil || got.Stage != tc.want {
				t.Fatalf("stage %q want %q: %v", got.Stage, tc.want, err)
			}
		})
	}
}
