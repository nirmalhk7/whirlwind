package workflow

import (
	"errors"
	"testing"
	"time"

	"whirlwind/internal/store"
)

func TestRuntimeLeaseOnSimulatedClockMovement(t *testing.T) {
	for _, tc := range []struct {
		name string
		move time.Duration
	}{
		{name: "backward before last durable heartbeat", move: -time.Second},
		{name: "wake at lease expiry", move: runtimeLeaseLifetime},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			engine, task, cwd := testEngine(t)
			project := loadActionTestProject(t, engine, task)
			attempt := newLeaseTestAttempt(engine, task, project, cwd, "clock-movement")
			requireWorkflowSuccess(t, attempt.launch())
			started := storedAttempt(t, engine, attempt.id)
			heartbeat, err := time.Parse(time.RFC3339Nano, started.WorkerHeartbeatAt)
			requireWorkflowSuccess(t, err)
			heartbeat = heartbeat.Add(runtimeHeartbeatInterval)
			requireWorkflowSuccess(t, attempt.updateRuntimeState(ctx, heartbeat, heartbeat, "adapter_running"))
			before, err := engine.Store.Get(ctx, "sessions", attempt.id)
			requireWorkflowSuccess(t, err)
			lease := storedAttempt(t, engine, attempt.id)
			if lease.WorkerHeartbeatAt != heartbeat.Format(time.RFC3339Nano) || lease.DeadlineAt != started.DeadlineAt {
				t.Fatalf("normal heartbeat did not renew the lease independently of the hard deadline: %+v", lease)
			}

			observed := heartbeat.Add(tc.move)
			if err := attempt.updateRuntimeState(ctx, observed, observed, "adapter_exited"); !errors.Is(err, store.ErrConflict) {
				t.Errorf("clock movement allowed a runtime state write: %v", err)
			}
			if runtimeLeaseActive(lease, observed) {
				t.Error("clock movement left the lease eligible for a worker result")
			}
			after, err := engine.Store.Get(ctx, "sessions", attempt.id)
			requireWorkflowSuccess(t, err)
			if after.Version != before.Version || string(after.Data) != string(before.Data) {
				t.Fatal("rejected observation changed the durable lease or process state")
			}
		})
	}
}
