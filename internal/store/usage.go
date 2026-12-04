package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"whirlwind/internal/model"
)

func txResource[T any](ctx context.Context, tx *sql.Tx, kind, id string) (T, int, error) {
	var value T
	var raw []byte
	var version int
	err := tx.QueryRowContext(ctx, "SELECT data,version FROM resources WHERE kind=? AND id=?", kind, id).Scan(&raw, &version)
	if errors.Is(err, sql.ErrNoRows) {
		return value, 0, ErrNotFound
	}
	if err != nil {
		return value, 0, err
	}
	err = json.Unmarshal(raw, &value)
	return value, version, err
}
func txValues[T any](ctx context.Context, tx *sql.Tx, kind string) (out []T, resultErr error) {
	rows, err := tx.QueryContext(ctx, "SELECT data FROM resources WHERE kind=? ORDER BY rowid", kind)
	if err != nil {
		return nil, err
	}
	defer func() { resultErr = errors.Join(resultErr, rows.Close()) }()
	out = []T{}
	for rows.Next() {
		var raw []byte
		var value T
		if err = rows.Scan(&raw); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(raw, &value); err != nil {
			return nil, err
		}
		out = append(out, value)
	}
	return out, rows.Err()
}

func (s *Store) CompleteUsage(ctx context.Context, entry model.UsageEntry, changes []Change) error {
	if err := s.Transaction(ctx, func(tx *sql.Tx) error { return completeUsageTx(ctx, tx, entry, changes) }); err != nil {
		return err
	}
	return s.syncCommittedRunLogs(ctx, changes)
}

func completeUsageTx(ctx context.Context, tx *sql.Tx, entry model.UsageEntry, changes []Change) error {
	completed, _, err := txResource[model.UsageEntry](ctx, tx, "usage", entry.AttemptID)
	if err == nil {
		if completed.TaskID != entry.TaskID {
			return ErrConflict
		}
		return nil
	}
	if !errors.Is(err, ErrNotFound) {
		return err
	}
	if err := prepareUsageEntry(&entry); err != nil {
		return err
	}
	if err := persistCompletedUsage(ctx, tx, entry); err != nil {
		return err
	}
	return applyUsageChanges(ctx, tx, changes)
}

func prepareUsageEntry(entry *model.UsageEntry) error {
	if entry.AttemptID == "" || entry.TaskID == "" {
		return errors.New("usage requires attempt and task identities")
	}
	if entry.RecordedAt == "" {
		entry.RecordedAt = time.Now().UTC().Format(time.RFC3339Nano)
	}
	return nil
}

func persistCompletedUsage(ctx context.Context, tx *sql.Tx, entry model.UsageEntry) error {
	if err := recordUsageEntry(ctx, tx, entry); err != nil {
		return err
	}
	return refreshResumedUsage(ctx, tx, entry)
}

func recordUsageEntry(ctx context.Context, tx *sql.Tx, entry model.UsageEntry) error {
	delta, err := usageDelta(ctx, tx, entry)
	if err != nil {
		return err
	}
	entry.Delta = delta
	if err := put(ctx, tx, "usage", entry.AttemptID, entry, 0); err != nil {
		return err
	}
	return settleBudgetReservation(ctx, tx, entry)
}

// A late snapshot changes only the delta of attempts that resumed directly
// from it. Their raw cumulative snapshots stay unchanged.
func refreshResumedUsage(ctx context.Context, tx *sql.Tx, baseline model.UsageEntry) error {
	if baseline.Usage == nil || baseline.Usage.Scope != "session" {
		return nil
	}
	entries, err := txValues[model.UsageEntry](ctx, tx, "usage")
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.ResumedFromAttemptID != baseline.AttemptID || !sameUsageSession(baseline, entry) ||
			entry.Usage == nil || entry.Usage.Scope != "session" {
			continue
		}
		if err := refreshResumedUsageEntry(ctx, tx, entry); err != nil {
			return err
		}
	}
	return nil
}

func refreshResumedUsageEntry(ctx context.Context, tx *sql.Tx, entry model.UsageEntry) error {
	_, version, err := txResource[model.UsageEntry](ctx, tx, "usage", entry.AttemptID)
	if err != nil {
		return err
	}
	entry.Delta, err = usageDelta(ctx, tx, entry)
	if err != nil {
		return err
	}
	if err := put(ctx, tx, "usage", entry.AttemptID, entry, version); err != nil {
		return err
	}
	return settleBudgetReservation(ctx, tx, entry)
}

func settleBudgetReservation(ctx context.Context, tx *sql.Tx, entry model.UsageEntry) error {
	reservation, version, err := txResource[model.BudgetReservation](ctx, tx, "budget_reservations", entry.AttemptID)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if reservation.TaskID != entry.TaskID {
		return ErrConflict
	}
	settleReservationUsage(&reservation, entry.Delta, entry.RecordedAt)
	return put(ctx, tx, "budget_reservations", entry.AttemptID, reservation, version)
}

func applyUsageChanges(ctx context.Context, tx *sql.Tx, changes []Change) error {
	for _, change := range changes {
		if err := put(ctx, tx, change.Kind, change.ID, change.Value, change.Expected); err != nil {
			return err
		}
	}
	return nil
}
func (s *Store) SettleUsage(ctx context.Context, entry model.UsageEntry) error {
	return s.CompleteUsage(ctx, entry, nil)
}
