package store

import (
	"context"
	"encoding/json"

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
	// SQLite can accept a raw NUL suffix that Go rejects. Also account for Go's
	// Unicode case folding, which matches a long s against the s in stage.
	return s.listRecords(ctx, `
SELECT rowid,id,version,data,updated_at FROM resources
WHERE kind='execution_plans' AND CASE
WHEN CAST(data AS TEXT) NOT GLOB '*"stage":"complete"*' THEN 1
WHEN instr(data, '"stage":"complete"') = 0 THEN 1
WHEN instr(data, char(0)) > 0 OR NOT json_valid(CAST(data AS TEXT)) THEN 1
ELSE (SELECT count(*) <> 1 OR COALESCE(max(field.type='text' AND field.value='complete'),0)=0
      FROM json_each(CAST(resources.data AS TEXT)) AS field
      WHERE lower(field.key) IN ('stage','ſtage'))
END
ORDER BY updated_at,id`)
}
