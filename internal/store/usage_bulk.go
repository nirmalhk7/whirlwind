package store

import (
	"context"
	"database/sql"
	"errors"

	"whirlwind/internal/model"
)

// TaskUsageReports computes the requested reports from a single ledger snapshot.
func (s *Store) TaskUsageReports(ctx context.Context, tasks []string) (map[string]*model.UsageReport, error) {
	if len(tasks) == 0 {
		return map[string]*model.UsageReport{}, nil
	}
	var reports map[string]*model.UsageReport
	err := s.Transaction(ctx, func(tx *sql.Tx) error {
		var err error
		reports, err = taskUsageReportsTx(ctx, tx, tasks)
		return err
	})
	return reports, err
}

func taskUsageReportsTx(ctx context.Context, tx *sql.Tx, tasks []string) (map[string]*model.UsageReport, error) {
	entries, err := txValues[model.UsageEntry](ctx, tx, "usage")
	if err != nil {
		return nil, err
	}
	reservations, err := txValues[model.BudgetReservation](ctx, tx, "budget_reservations")
	if err != nil {
		return nil, err
	}
	reports, seen := summarizeBulkUsage(tasks, entries, reservations)
	if err := addBulkLegacyUsage(ctx, tx, reports, seen); err != nil {
		return nil, err
	}
	return reports, nil
}

func summarizeBulkUsage(tasks []string, entries []model.UsageEntry, reservations []model.BudgetReservation) (map[string]*model.UsageReport, map[string]map[string]bool) {
	reports := make(map[string]*model.UsageReport, len(tasks))
	seen := make(map[string]map[string]bool, len(tasks))
	for _, task := range tasks {
		reports[task] = &model.UsageReport{TaskID: task, Entries: []model.UsageEntry{}, UncertainReservations: []model.BudgetReservation{}}
		seen[task] = map[string]bool{}
	}
	// Uncertainty matching in the single-task report sees every ledger row,
	// even when the matching entry belongs to a different task.
	hasUsage := make(map[string]bool, len(entries))
	for _, entry := range entries {
		hasUsage[entry.AttemptID] = true
		if report := reports[entry.TaskID]; report != nil {
			report.Entries = append(report.Entries, entry)
			seen[entry.TaskID][entry.AttemptID] = true
			addUsageEntry(report, entry)
		}
	}
	for _, reservation := range reservations {
		if report := reports[reservation.TaskID]; report != nil && reservation.Kind != model.PreparationCapacityReservation {
			addTaskReservation(func(id string) bool { return hasUsage[id] }, reservation, seen[reservation.TaskID], report)
		}
	}
	return reports, seen
}

func addBulkLegacyUsage(ctx context.Context, tx *sql.Tx, reports map[string]*model.UsageReport, seen map[string]map[string]bool) (resultErr error) {
	// Only JSON strings compare equal to the original SQL's bound TEXT task ID.
	rows, err := tx.QueryContext(ctx, `SELECT id,data,json_extract(data,'$.plan_id') FROM resources
		WHERE kind='sessions' AND typeof(json_extract(data,'$.plan_id'))='text' ORDER BY rowid`)
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, rows.Close()) }()
	for rows.Next() {
		var id, task string
		var raw []byte
		if err := rows.Scan(&id, &raw, &task); err != nil {
			return err
		}
		if report := reports[task]; report != nil && !seen[task][id] {
			if err := appendLegacyUsage(id, raw, report); err != nil {
				return err
			}
		}
	}
	return rows.Err()
}
