package main

import (
	"context"
	"encoding/json"
	"io"

	"whirlwind/internal/store"
)

// Keep this projection aligned with the fast Node SQLite path in launcher-verification-logs.mjs.
const verificationLogJobsSQL = `SELECT json_extract(manifest, '$.root'), json_extract(manifest, '$.job_id')
FROM (
  SELECT json_extract(data, '$.runner_manifest') AS manifest
    FROM resources WHERE kind = 'verification' AND json_valid(data)
  UNION ALL
  SELECT json_extract(data, '$.input.manifest')
    FROM resources WHERE kind = 'operations' AND json_valid(data)
      AND json_extract(data, '$.kind') = 'project_setup'
) WHERE json_valid(manifest)`

type verificationLogJob struct {
	Root string `json:"root"`
	ID   string `json:"id"`
}

// writeVerificationLogJobs supplies manifest references for launchers without Node SQLite.
func writeVerificationLogJobs(ctx context.Context, path string, output io.Writer) error {
	state, err := store.OpenReadOnly(path)
	if err != nil {
		return err
	}
	defer func() { _ = state.Close() }()
	rows, err := state.DB.QueryContext(ctx, verificationLogJobsSQL)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	jobs := []verificationLogJob{}
	for rows.Next() {
		var root, id any
		if err := rows.Scan(&root, &id); err != nil {
			return err
		}
		jobRoot, rootOK := root.(string)
		name, nameOK := id.(string)
		if rootOK && nameOK {
			jobs = append(jobs, verificationLogJob{Root: jobRoot, ID: name})
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return json.NewEncoder(output).Encode(jobs)
}
