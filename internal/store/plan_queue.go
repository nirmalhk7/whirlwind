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
