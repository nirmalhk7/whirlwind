package store

import (
	"context"
	"encoding/json"
	"fmt"

	"whirlwind/internal/model"
)

// ListExecutionPlanCandidates prefilters queue scans by possible stage values.
// Check all top-level values so legacy keys, escaped strings and duplicate keys
// can still be resolved by the caller's normal ExecutionPlan decode.
func (s *Store) ListExecutionPlanCandidates(ctx context.Context, stages []string) ([]model.Record, error) {
	filter, err := json.Marshal(stages)
	if err != nil {
		return nil, err
	}
	return s.listRecords(ctx, `
SELECT rowid,id,version,data,updated_at FROM resources
WHERE kind='execution_plans' AND EXISTS (
	SELECT 1 FROM json_each(resources.data) AS field
	WHERE field.type='text' AND field.value IN (SELECT value FROM json_each(?))
)
ORDER BY updated_at,id`, string(filter))
}

// ListLocalApprovalCandidates skips records with one unambiguous complete
// stage. Ambiguous and legacy records still go through the caller's Go decoder.
func (s *Store) ListLocalApprovalCandidates(ctx context.Context) ([]model.Record, error) {
	return s.listRecords(ctx, executionPlanRowsSQL+noncompletePlanSQL+") ORDER BY updated_at,id")
}

// ListDispatchCandidates skips completed plans unless a worker still owns them.
// The dispatcher orders the runnable records by timestamp and rowid.
func (s *Store) ListDispatchCandidates(ctx context.Context, runningIDs []string) ([]model.Record, error) {
	// Let the usual scan surface unreadable legacy row metadata before dispatch.
	query := executionPlanRowsSQL + "typeof(version) <> 'integer' OR id IS NULL OR updated_at IS NULL OR " + noncompletePlanSQL
	if len(runningIDs) == 0 {
		return s.listRecords(ctx, query+")")
	}
	// IDs from legacy BLOB rows must match by their original bytes.
	encoded := make([]string, len(runningIDs))
	for i, id := range runningIDs {
		encoded[i] = fmt.Sprintf("%X", id)
	}
	filter, err := json.Marshal([2][]string{runningIDs, encoded})
	if err != nil {
		return nil, err
	}
	return s.listRecords(ctx, query+`
OR id IN (SELECT value FROM json_each(?1, '$[0]'))
OR (typeof(id)='blob' AND hex(id) IN (SELECT value FROM json_each(?1, '$[1]'))))`, string(filter))
}

const executionPlanRowsSQL = `SELECT rowid,id,version,data,updated_at FROM resources WHERE kind='execution_plans' AND (`

// Check for raw NULs in the database's encoding before parsing. SQLite can
// accept a NUL suffix that Go rejects. Go's field matching folds long s into s.
const noncompletePlanSQL = `CASE
WHEN CAST(data AS TEXT) NOT GLOB '*"stage":"complete"*' THEN 1
WHEN instr(CAST(CAST(data AS TEXT) AS BLOB), CAST(char(0) AS BLOB)) > 0 OR NOT json_valid(CAST(data AS TEXT)) THEN 1
ELSE (SELECT count(*) <> 1 OR COALESCE(max(field.type='text' AND field.value='complete'),0)=0
      FROM json_each(CAST(resources.data AS TEXT)) AS field
      WHERE lower(field.key) IN ('stage','ſtage'))
END`
