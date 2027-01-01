package evaluation

import (
	"context"
	"errors"
	"testing"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

func TestReportPropagatesCancellationAfterGroupedUsageRead(t *testing.T) {
	db, err := store.Open(store.StateDatabasePath(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ids := []string{"task-a", "task-b"}
	for _, id := range ids {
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
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	records, err := loadEvaluationRecords(ctx, db)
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
	usage, err := db.TaskUsageReports(ctx, ids)
	if err != nil {
		t.Fatal(err)
	}
	loaded := loadedEvaluation{tasks: tasks, known: known, data: data, usage: usage}
	report, err := reportFromUsage(ctx, db, loaded)
	if err != nil || report.VerifiedTasks != len(ids) {
		t.Fatalf("fixture verified tasks = %d, error = %v", report.VerifiedTasks, err)
	}
	cancel()
	report, err = reportFromUsage(ctx, db, loaded)
	if !errors.Is(err, context.Canceled) || len(report.Results) != 0 {
		t.Fatalf("canceled report has %d results and error %v, want no results and context.Canceled", len(report.Results), err)
	}
}
