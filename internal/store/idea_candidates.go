package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"whirlwind/internal/model"
)

// ReserveIdeaCandidate records an allowance before generation. A process
// restart reuses the unfinished logical candidate rather than spending another.
// The caller must own the project's generation lease while invoking the model.
func (s *Store) ReserveIdeaCandidate(ctx context.Context, runID, direction string) (id string, ordinal int, err error) {
	err = s.Transaction(ctx, func(tx *sql.Tx) error {
		var state string
		if err := tx.QueryRowContext(ctx, "SELECT candidate_count,status FROM ideation_directions WHERE run_id=? AND direction=?", runID, direction).Scan(&ordinal, &state); err != nil {
			return err
		}
		if state == "completed" {
			return ErrConflict
		}
		err := tx.QueryRowContext(ctx, "SELECT candidate_id,ordinal FROM idea_candidates WHERE run_id=? AND direction=? AND status IN ('generating','generated') ORDER BY ordinal DESC LIMIT 1", runID, direction).Scan(&id, &ordinal)
		if err == nil {
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if ordinal >= 5 {
			return ErrConflict
		}
		ordinal++
		id = model.NewIdeaID()
		if _, err := tx.ExecContext(ctx, "INSERT INTO idea_candidates(candidate_id,run_id,direction,ordinal,status) VALUES(?,?,?,?,'generating')", id, runID, direction, ordinal); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "UPDATE ideation_directions SET candidate_count=?,status='running' WHERE run_id=? AND direction=?", ordinal, runID, direction)
		return err
	})
	return
}

func (s *Store) GeneratedIdeaCandidate(ctx context.Context, id string) (model.Direction, bool, error) {
	var status, content string
	if err := s.DB.QueryRowContext(ctx, "SELECT status,content FROM idea_candidates WHERE candidate_id=?", id).Scan(&status, &content); err != nil {
		return model.Direction{}, false, err
	}
	if status != "generated" {
		return model.Direction{}, false, nil
	}
	var candidate model.Direction
	err := json.Unmarshal([]byte(content), &candidate)
	return candidate, true, err
}

// CompleteIdeaCandidate commits one direction immediately. A later direction's
// model failure cannot roll back this accepted idea. A nil idea records a
// completed rejection, allowing the next bounded candidate reservation.
func (s *Store) CompleteIdeaCandidate(ctx context.Context, id string, idea *model.Idea, reason string) error {
	_, err := s.completeIdeaCandidate(ctx, id, idea, reason)
	return err
}

// PublishIdeaCandidate reports whether the content passed the duplicate check
// and became a draft. A repeat consumes the reservation as a rejection.
func (s *Store) PublishIdeaCandidate(ctx context.Context, id string, idea model.Idea) (bool, error) {
	return s.completeIdeaCandidate(ctx, id, &idea, "")
}

func (s *Store) completeIdeaCandidate(ctx context.Context, id string, idea *model.Idea, reason string) (bool, error) {
	published := false
	err := s.Transaction(ctx, func(tx *sql.Tx) error {
		var err error
		published, err = completeIdeaCandidateTx(ctx, tx, id, idea, reason)
		return err
	})
	return published, err
}

// RecordGeneratedIdeaCandidates freezes model output before content validation. The
// candidate allowance already exists; no model-provided identity creates one.
func (s *Store) RecordGeneratedIdeaCandidates(ctx context.Context, candidates map[string]model.Direction) error {
	return s.Transaction(ctx, func(tx *sql.Tx) error {
		for id, candidate := range candidates {
			if err := recordGeneratedIdeaCandidateTx(ctx, tx, id, candidate); err != nil {
				return err
			}
		}
		return nil
	})
}

func completeIdeaCandidateTx(ctx context.Context, tx *sql.Tx, id string, idea *model.Idea, reason string) (bool, error) {
	var run, direction, state, project, runStatus string
	if err := tx.QueryRowContext(ctx, "SELECT c.run_id,c.direction,c.status,r.project_id,r.status FROM idea_candidates c JOIN ideation_runs r ON r.run_id=c.run_id WHERE c.candidate_id=?", id).Scan(&run, &direction, &state, &project, &runStatus); err != nil {
		return false, err
	}
	if (state != "generating" && state != "generated") || (runStatus != "running" && runStatus != "queued") {
		return false, ErrConflict
	}
	if idea == nil {
		if reason == "" {
			return false, ErrConflict
		}
		_, err := tx.ExecContext(ctx, "UPDATE idea_candidates SET status='rejected',reason=? WHERE candidate_id=?", reason, id)
		return false, err
	}
	if idea.ID != id || idea.ProjectID != project || idea.RunID != run || idea.Direction != direction {
		return false, ErrConflict
	}
	if err := checkIdeationDraftLimit(ctx, tx, project); err != nil {
		return false, err
	}
	fingerprint := model.ProposalFingerprint(project, idea.Why, idea.Mechanism, idea.Components)
	outcome, err := compareIdeaCandidate(ctx, tx, *idea, fingerprint)
	if err != nil {
		return false, err
	}
	if outcome == "duplicate" {
		_, err := tx.ExecContext(ctx, "UPDATE idea_candidates SET status='rejected',fingerprint=?,reason='exact fingerprint matches an earlier project proposal' WHERE candidate_id=?", fingerprint, id)
		return false, err
	}
	draft := *idea
	draft.NoveltyMethod, draft.NoveltyOutcome = model.IdeaExactFingerprintMethod, outcome
	return saveAcceptedIdeaCandidate(ctx, tx, draft)
}

func saveAcceptedIdeaCandidate(ctx context.Context, tx *sql.Tx, idea model.Idea) (bool, error) {
	if err := put(ctx, tx, "ideas", idea.ID, idea, 0); err != nil {
		return false, err
	}
	var data []byte
	if err := tx.QueryRowContext(ctx, "SELECT data FROM resources WHERE kind='ideas' AND id=?", idea.ID).Scan(&data); err != nil {
		return false, err
	}
	var saved model.Idea
	if err := json.Unmarshal(data, &saved); err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE idea_candidates SET status='accepted',fingerprint=?,content=? WHERE candidate_id=?", saved.Fingerprint, string(data), idea.ID); err != nil {
		return false, err
	}
	_, err := tx.ExecContext(ctx, "UPDATE ideation_directions SET status='completed',idea_id=?,error_reason='' WHERE run_id=? AND direction=?", idea.ID, idea.RunID, idea.Direction)
	return err == nil, err
}

func recordGeneratedIdeaCandidateTx(ctx context.Context, tx *sql.Tx, id string, candidate model.Direction) error {
	var direction, status, runStatus string
	if err := tx.QueryRowContext(ctx, "SELECT c.direction,c.status,r.status FROM idea_candidates c JOIN ideation_runs r ON r.run_id=c.run_id WHERE c.candidate_id=?", id).Scan(&direction, &status, &runStatus); err != nil {
		return err
	}
	if candidate.ID != id || candidate.Category != direction || status != "generating" || (runStatus != "running" && runStatus != "queued") {
		return ErrConflict
	}
	raw, err := json.Marshal(candidate)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE idea_candidates SET status='generated',fingerprint=?,content=? WHERE candidate_id=?", model.Fingerprint(raw), string(raw), id); err != nil {
		return err
	}
	return nil
}
