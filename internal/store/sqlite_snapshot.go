package store

import (
	"context"
	"errors"
	"fmt"
)

// WriteSQLiteSnapshot writes an independent SQLite image to a new path. SQLite
// reads committed WAL frames as part of its snapshot and omits deleted content.
func (s *Store) WriteSQLiteSnapshot(ctx context.Context, destination string) error {
	if _, err := s.DB.ExecContext(ctx, "VACUUM main INTO ?", destination); err != nil {
		return fmt.Errorf("snapshot SQLite state: %w", err)
	}
	return nil
}

// CheckSQLiteSnapshot checks the database structure without making repairs.
func (s *Store) CheckSQLiteSnapshot(ctx context.Context) error {
	var result string
	if err := s.DB.QueryRowContext(ctx, "PRAGMA main.integrity_check(1)").Scan(&result); err != nil {
		return fmt.Errorf("check SQLite snapshot integrity: %w", err)
	}
	if result != "ok" {
		return errors.New("SQLite snapshot failed integrity check")
	}
	return nil
}
