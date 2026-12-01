package store

import (
	"context"
	"database/sql"
	"errors"

	"whirlwind/internal/model"
)

// Compare against durable project history inside the publication transaction.
// Candidate rows that failed qualification never become comparison history.
func compareIdeaCandidate(ctx context.Context, tx *sql.Tx, idea model.Idea, fingerprint string) (string, error) {
	if fingerprint == "" {
		return "unavailable", nil
	}
	var matches int
	var matchesPredecessor bool
	err := tx.QueryRowContext(ctx, `
		SELECT COUNT(*), COALESCE(MAX(p.id=?), 0)
		FROM proposals p
		WHERE p.project_id=? AND p.fingerprint=? AND p.id<>?
		  AND NOT EXISTS (
		      SELECT 1 FROM idea_candidates c WHERE c.candidate_id=p.id AND c.status<>'accepted'
		  )`, idea.PredecessorID, idea.ProjectID, fingerprint, idea.ID).Scan(&matches, &matchesPredecessor)
	if err != nil {
		return "", err
	}
	if matches == 0 {
		return "distinct", nil
	}
	if matchesPredecessor {
		_, _, err := pendingProposalReconsideration(ctx, tx, idea.ProjectID, idea.PredecessorID, idea.RevisitReason)
		if err == nil {
			return "reconsidered", nil
		}
		if !errors.Is(err, ErrNotFound) {
			return "", err
		}
	}
	return "duplicate", nil
}
