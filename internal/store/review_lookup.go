package store

import "context"

const latestPlanReviewSQL = `SELECT data FROM resources WHERE rowid = (
	SELECT rowid FROM (
		SELECT rowid,updated_at,id FROM resources
		WHERE kind='reviews' AND id COLLATE BINARY >= ? AND id COLLATE BINARY < ?
		UNION ALL
		SELECT rowid,updated_at,id FROM resources
		WHERE kind='reviews' AND id COLLATE BINARY >= CAST(? AS BLOB) AND id COLLATE BINARY < CAST(? AS BLOB)
	) ORDER BY updated_at DESC,id DESC LIMIT 1
)`

// LatestPlanReview returns the same last review as scanning by update time and
// ID, without reading unrelated payloads. Include legacy byte-backed IDs.
func (s *Store) LatestPlanReview(ctx context.Context, planVersionID string) ([]byte, error) {
	// ':' increments to ';', so the half-open range matches exactly the
	// bytewise planVersionID+":" prefix, even for IDs with LIKE metacharacters.
	lo, hi := planVersionID+":", planVersionID+";"
	var data []byte
	err := s.DB.QueryRowContext(ctx, latestPlanReviewSQL, lo, hi, lo, hi).Scan(&data)
	return data, err
}
