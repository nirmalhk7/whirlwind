package evaluation

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

type cancelAtErrContext struct {
	context.Context
	cancelAt int64
	calls    atomic.Int64
	done     chan struct{}
	once     sync.Once
}

func newCancelAtErrContext(cancelAt int64) *cancelAtErrContext {
	return &cancelAtErrContext{Context: context.Background(), cancelAt: cancelAt, done: make(chan struct{})}
}

func (c *cancelAtErrContext) Done() <-chan struct{} { return c.done }

func (c *cancelAtErrContext) Err() error {
	if c.calls.Add(1) >= c.cancelAt {
		c.once.Do(func() { close(c.done) })
		return context.Canceled
	}
	return nil
}

func TestLoadPropagatesCancellationAfterGroupedUsageRead(t *testing.T) {
	db, err := store.Open(store.StateDatabasePath(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, id := range []string{"task-a", "task-b"} {
		provenance := model.Provenance{Task: id, PlanVersion: 1, Head: "head", Base: "base", PolicyHash: "policy", VerificationID: "verification-" + id}
		task := model.ExecutionPlan{
			ID: id, PlanVersion: 1, Stage: "complete", ChecksPassed: true, Score: 9,
			ReviewedCommit: provenance.Head, Base: provenance.Base,
			VerificationID: provenance.VerificationID, ReviewID: "review-" + id,
		}
		if err := db.Put(t.Context(), "execution_plans", id, task, 0); err != nil {
			t.Fatal(err)
		}
		if err := db.Put(t.Context(), "verification", task.VerificationID, map[string]any{"stage": "complete", "provenance": provenance}, 0); err != nil {
			t.Fatal(err)
		}
		review := model.Review{Score: 9, Provenance: &model.Provenance{
			Task: id, PlanVersion: 1, Head: provenance.Head, Base: provenance.Base,
			PolicyHash: provenance.PolicyHash, VerificationID: task.VerificationID,
		}}
		if err := db.Put(t.Context(), "reviews", task.ReviewID, review, 0); err != nil {
			t.Fatal(err)
		}
		if !verified(t.Context(), db, task) {
			t.Fatalf("fixture task %q is not verification-eligible", id)
		}
	}

	// Count context checks through the same durable reads that precede verification.
	probe := newCancelAtErrContext(int64(^uint64(0) >> 1))
	records, err := loadEvaluationRecords(probe, db)
	if err != nil {
		t.Fatal(err)
	}
	data, err := loadSampleData(records)
	if err != nil {
		t.Fatal(err)
	}
	tasks, known, err := evaluationTasks(records["execution_plans"])
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, len(tasks)+len(data.attempts))
	for id := range known {
		ids = append(ids, id)
	}
	for id := range data.attempts {
		if !known[id] {
			ids = append(ids, id)
		}
	}
	if _, err := db.TaskUsageReports(probe, ids); err != nil {
		t.Fatal(err)
	}

	ctx := newCancelAtErrContext(probe.calls.Load() + 1)
	if _, err := Load(ctx, db); !errors.Is(err, context.Canceled) {
		t.Fatalf("Load error = %v, want context.Canceled after the grouped usage read", err)
	}
}
