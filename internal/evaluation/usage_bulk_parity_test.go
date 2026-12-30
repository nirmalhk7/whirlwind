package evaluation

import (
	"fmt"
	"reflect"
	"testing"

	"whirlwind/internal/model"
)

func TestGroupedUsageMatchesIndividualReports(t *testing.T) {
	db := usageFixture(t, 21)
	if err := db.Put(t.Context(), "usage", "unattributed", model.UsageEntry{AttemptID: "unattributed"}, 0); err != nil {
		t.Fatal(err)
	}
	if err := db.Put(t.Context(), "budget_reservations", "unattributed", model.BudgetReservation{AttemptID: "unattributed", Status: "uncertain"}, 0); err != nil {
		t.Fatal(err)
	}
	ids := []string{"", "work-op", "absent", "plan-00001"}
	for i := 1; i <= 21; i++ {
		ids = append(ids, fmt.Sprintf("plan-%05d", i))
	}
	reports, err := db.TaskUsageReports(t.Context(), ids)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		want, err := db.TaskUsage(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(reports[id], &want) {
			t.Errorf("report %q differs from the individual report", id)
		}
	}
}
