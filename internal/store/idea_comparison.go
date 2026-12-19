package store

import (
	"context"
	"database/sql"

	"whirlwind/internal/model"
)

// Compare against durable project history inside the publication transaction.
// Candidate rows that failed qualification never become comparison history.
func compareIdeaCandidate(ctx context.Context, tx *sql.Tx, idea model.Idea, fingerprint string) (string, error) {
	if fingerprint == "" {
		return "unavailable", nil
	}
	var matches int
	err := tx.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM proposals p
		WHERE p.project_id=? AND p.fingerprint=? AND p.id<>?
		  AND NOT EXISTS (
		      SELECT 1 FROM idea_candidates c WHERE c.candidate_id=p.id AND c.status<>'accepted'
		  )`, idea.ProjectID, fingerprint, idea.ID).Scan(&matches)
	if err != nil {
		return "", err
	}
	if matches == 0 {
		return "distinct", nil
	}
	return "duplicate", nil
}
