package evaluation

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

func usageFixture(t testing.TB, n int) *store.Store {
	t.Helper()
	db, err := store.Open(store.StateDatabasePath(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	tx, err := db.DB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	put := func(kind, id string, value any) {
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec("INSERT INTO resources VALUES(?,?,1,?,'same')", kind, id, string(data)); err != nil {
			t.Fatal(err)
		}
	}
	tokens, cost, ms := int64(3210), 0.125, int64(371)
	for i := range n {
		id := fmt.Sprintf("plan-%05d", n-i)
		put("execution_plans", id, model.ExecutionPlan{ID: id, Stage: []string{"complete", "cancelled", "coding"}[i%3]})
		for j := range 4 {
			attempt := fmt.Sprintf("%s-%d", id, 3-j)
			kind := []string{"code", "review", "verification", "preflight"}[j]
			delta := &model.Usage{Scope: "attempt", TotalTokens: &tokens, Cost: &cost}
			if i%5 == 0 {
				delta = nil
			}
			put("usage", attempt, model.UsageEntry{AttemptID: attempt, TaskID: id, Kind: kind, Role: kind, ElapsedMS: ms, Delta: delta, Usage: delta})
			resID := attempt
			if j == 0 {
				resID = id + "-reservation-only"
			}
			put("budget_reservations", attempt, model.BudgetReservation{TaskID: id, AttemptID: resID, Kind: kind, Status: []string{"uncertain", "active", "uncertain_released", "cancelled", "complete"}[(i+j)%5], Tokens: tokens, Cost: cost, RuntimeUnknown: i%5 == 0})
			put("sessions", attempt, model.Attempt{Task: id, Role: kind, ElapsedMS: &ms, Finished: true})
		}
		put("sessions", id+"-legacy", model.Attempt{Task: id, Role: "code", Finished: i%2 == 0})
	}
	put("sessions", "background", model.Attempt{Task: "work-op", Role: "ideate", OperationID: "op", ElapsedMS: &ms})
	put("sessions", "unattributed", model.Attempt{Role: "review"})
	put("sessions", "null-task", map[string]any{"plan_id": nil})
	put("usage", "cross", model.UsageEntry{TaskID: "work-op", AttemptID: "globally-seen", Kind: "code", Delta: &model.Usage{TotalTokens: &tokens}})
	put("budget_reservations", "cross", model.BudgetReservation{TaskID: "plan-00001", AttemptID: "globally-seen", Status: "uncertain"})
	put("budget_reservations", "prepare", model.BudgetReservation{TaskID: "plan-00001", AttemptID: "prepare", Status: "active", Kind: model.PreparationCapacityReservation})
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return db
}

func BenchmarkEvaluationLedger(b *testing.B) {
	for _, n := range []int{100, 500, 1000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			db := usageFixture(b, n)
			for b.Loop() {
				r, err := Load(b.Context(), db)
				if err != nil || r.Tasks != n || r.OperationRuns != 2 {
					b.Fatalf("report tasks %d operations %d: %v", r.Tasks, r.OperationRuns, err)
				}
			}
		})
	}
}

func TestEvaluationLedgerDigest(t *testing.T) {
	if os.Getenv("WW_LEDGER_DIGEST") == "" {
		t.Skip("benchmark parity probe")
	}
	db := usageFixture(t, 100)
	r, err := Load(t.Context(), db)
	if err != nil || r.Tasks != 100 || r.OperationRuns != 2 {
		t.Fatalf("report tasks %d operations %d: %v", r.Tasks, r.OperationRuns, err)
	}
	index := len(r.Results) - r.OperationRuns
	slices.SortFunc(r.Results[index:], func(a, b TaskResult) int { return strings.Compare(a.ID, b.ID) })
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Printf("digest %x\n", sha256.Sum256(data))
}
