package store

import (
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
)

//go:embed schema.sql
var currentSchema string

const currentSchemaVersion = 1

var errUnsupportedSchema = errors.New("unsupported Whirlwind database schema")

// initializeSchema creates or adopts the supported layout atomically. A
// database from before version stamping is adopted only if its core matches.
func (s *Store) initializeSchema() error {
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	version, err := checkStateSchema(tx, true)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(currentSchema); err != nil {
		return err
	}
	if version == 0 {
		if _, err := tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", currentSchemaVersion)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

type schemaQuerier interface {
	QueryRow(query string, args ...any) *sql.Row
}

func checkStateSchema(q schemaQuerier, allowEmpty bool) (int, error) {
	var version int
	if err := q.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return 0, err
	}
	if version != 0 && version != currentSchemaVersion {
		return 0, fmt.Errorf("%w: version %d (this build supports %d)", errUnsupportedSchema, version, currentSchemaVersion)
	}
	var empty, compatible bool
	err := q.QueryRow(`SELECT
	 NOT EXISTS(SELECT 1 FROM sqlite_schema WHERE name NOT GLOB 'sqlite_*'),
	 NOT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name='execution_plans') AND
	 (SELECT count(*) FROM sqlite_schema WHERE type='table' AND name IN ('resources','ideas','projects','plans'))=4 AND
	 COALESCE((SELECT group_concat(name,',') FROM (SELECT name FROM pragma_table_info('resources') ORDER BY cid)),'')='kind,id,version,data,updated_at' AND
	 COALESCE((SELECT group_concat(name,',') FROM (SELECT name FROM pragma_table_info('ideas') ORDER BY cid)),'')='idea_id,project_id,run_id,idea_title,idea_type,what,why,where,how,status,timestamp' AND
	 COALESCE((SELECT group_concat(name,',') FROM (SELECT name FROM pragma_table_info('projects') ORDER BY cid)),'')='project_id,project_name,project_path,status,timestamp' AND
	 COALESCE((SELECT group_concat(name,',') FROM (SELECT name FROM pragma_table_info('plans') ORDER BY cid)),'')='plan_id,idea_id,plan_path,status,timestamp'
	`).Scan(&empty, &compatible)
	if err != nil {
		return 0, err
	}
	if compatible || (allowEmpty && empty && version == 0) {
		return version, nil
	}
	return 0, fmt.Errorf("%w: version %d has an unrecognized layout; use a compatible build with a separate data directory", errUnsupportedSchema, version)
}
