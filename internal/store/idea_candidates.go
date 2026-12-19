package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strings"

	"whirlwind/internal/minilm"
	"whirlwind/internal/model"
)

const ideaCandidateNoveltyPrefix = "semantic_novelty:"
const ideaCandidateSimilarityPrefix = "local_similarity_v1:"
const ideaCandidateSimilarityMethod = "all-MiniLM-L6-v2"
const ideaCandidateSimilarityCutoff = 0.75
const ideaCandidateSimilaritySkippedReason = "default MiniLM model is not installed"
const updateLocalSimilarityReceiptQuery = "UPDATE idea_candidates SET reason=? WHERE candidate_id=? AND status='generated'"

type ideaCandidateSimilarity struct {
	IdeaCRC32            string   `json:"idea_crc32,omitempty"`
	CandidateFingerprint string   `json:"candidate_fingerprint"`
	HistoryFingerprint   string   `json:"history_fingerprint"`
	LeaseFence           int64    `json:"lease_fence"`
	Method               string   `json:"method"`
	Cutoff               float64  `json:"cutoff"`
	MatchID              string   `json:"match_id"`
	Version              int      `json:"version"`
	MaximumScore         *float64 `json:"maximum_score,omitempty"`
	SkippedReason        string   `json:"skipped_reason,omitempty"`
}

type ideaCandidateNovelty struct {
	IdeaCRC32  string `json:"idea_crc32,omitempty"`
	Decision   string `json:"decision"`
	ProposalID string `json:"proposal_id,omitempty"`
}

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

// IdeaCandidateNovelty returns a durable semantic check made for generated content.
func (s *Store) IdeaCandidateNovelty(ctx context.Context, id string) (decision, proposalID string, found bool, err error) {
	var status, reason string
	if err := s.DB.QueryRowContext(ctx, "SELECT status,reason FROM idea_candidates WHERE candidate_id=?", id).Scan(&status, &reason); err != nil {
		return "", "", false, err
	}
	if status != "generated" || !strings.HasPrefix(reason, ideaCandidateNoveltyPrefix) {
		return "", "", false, nil
	}
	var result ideaCandidateNovelty
	if err := json.Unmarshal([]byte(strings.TrimPrefix(reason, ideaCandidateNoveltyPrefix)), &result); err != nil {
		return "", "", false, err
	}
	return result.Decision, result.ProposalID, true, nil
}

// RecordIdeaCandidateNovelty stores the bounded judgment on the reserved row,
// so a resumed run reuses it rather than spending another comparison call.
func (s *Store) RecordIdeaCandidateNovelty(ctx context.Context, id, decision, proposalID string) error {
	if decision == "" {
		return ErrConflict
	}
	raw, err := json.Marshal(ideaCandidateNovelty{IdeaCRC32: model.IdeaCRC32(id), Decision: decision, ProposalID: proposalID})
	if err != nil {
		return err
	}
	marker := ideaCandidateNoveltyPrefix + string(raw)
	return s.Transaction(ctx, func(tx *sql.Tx) error {
		var status, runStatus, reason string
		if err := tx.QueryRowContext(ctx, "SELECT c.status,r.status,c.reason FROM idea_candidates c JOIN ideation_runs r ON r.run_id=c.run_id WHERE c.candidate_id=?", id).Scan(&status, &runStatus, &reason); err != nil {
			return err
		}
		if status != "generated" || (runStatus != "running" && runStatus != "queued") {
			return ErrConflict
		}
		if strings.HasPrefix(reason, ideaCandidateNoveltyPrefix) {
			if reason == marker {
				return nil
			}
			return ErrConflict
		}
		_, err := tx.ExecContext(ctx, updateLocalSimilarityReceiptQuery, marker, id)
		return err
	})
}

// RecordLocalIdeaSimilarity stores the fresh local MiniLM score for the frozen
// generated payload. A resumed run must call it again under its live lease.
func (s *Store) RecordLocalIdeaSimilarity(ctx context.Context, id string, score float64, matchID string) error {
	if math.IsNaN(score) || math.IsInf(score, 0) || score < -1 || score > 1 {
		return ErrConflict
	}
	return s.Transaction(ctx, func(tx *sql.Tx) error {
		return recordLocalIdeaSimilarityTx(ctx, tx, id, score, matchID)
	})
}

// RecordLocalIdeaSimilaritySkipped records that the default local model was
// absent. Publication still validates this fresh receipt and exact fingerprints.
func (s *Store) RecordLocalIdeaSimilaritySkipped(ctx context.Context, id string) error {
	installed, err := minilm.Installed()
	if err != nil {
		return err
	}
	if installed {
		return ErrConflict
	}
	return s.Transaction(ctx, func(tx *sql.Tx) error {
		candidate, err := loadLocalSimilarityCandidate(ctx, tx, id)
		if err != nil {
			return err
		}
		historyFingerprint, err := ideaHistoryFingerprint(ctx, tx, candidate.project, candidate.runID)
		if err != nil {
			return err
		}
		receipt := ideaCandidateSimilarity{
			IdeaCRC32: model.IdeaCRC32(id), CandidateFingerprint: candidate.fingerprint, HistoryFingerprint: historyFingerprint,
			LeaseFence: candidate.fence.Fence, Method: ideaCandidateSimilarityMethod,
			Cutoff: ideaCandidateSimilarityCutoff, Version: 1,
			SkippedReason: ideaCandidateSimilaritySkippedReason,
		}
		body, err := json.Marshal(receipt)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, updateLocalSimilarityReceiptQuery, ideaCandidateSimilarityPrefix+string(body), id)
		return err
	})
}

type localSimilarityCandidate struct {
	runID, project, fingerprint string
	fence                       Lease
}

func recordLocalIdeaSimilarityTx(ctx context.Context, tx *sql.Tx, id string, score float64, matchID string) error {
	candidate, err := loadLocalSimilarityCandidate(ctx, tx, id)
	if err != nil {
		return err
	}
	if err := validateSimilarityMatch(ctx, tx, candidate, id, score, matchID); err != nil {
		return err
	}
	historyFingerprint, err := ideaHistoryFingerprint(ctx, tx, candidate.project, candidate.runID)
	if err != nil {
		return err
	}
	receipt := ideaCandidateSimilarity{
		IdeaCRC32: model.IdeaCRC32(id), CandidateFingerprint: candidate.fingerprint, HistoryFingerprint: historyFingerprint,
		LeaseFence: candidate.fence.Fence, Method: ideaCandidateSimilarityMethod,
		Cutoff: ideaCandidateSimilarityCutoff, MatchID: matchID, Version: 1, MaximumScore: &score,
	}
	body, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, updateLocalSimilarityReceiptQuery, ideaCandidateSimilarityPrefix+string(body), id)
	return err
}

func loadLocalSimilarityCandidate(ctx context.Context, tx *sql.Tx, id string) (localSimilarityCandidate, error) {
	var candidate localSimilarityCandidate
	var direction, runStatus, status, content string
	if err := tx.QueryRowContext(ctx, `
		SELECT c.run_id,r.project_id,c.direction,r.status,c.status,c.fingerprint,c.content
		FROM idea_candidates c JOIN ideation_runs r ON r.run_id=c.run_id WHERE c.candidate_id=?`, id).
		Scan(&candidate.runID, &candidate.project, &direction, &runStatus, &status, &candidate.fingerprint, &content); err != nil {
		return candidate, err
	}
	fence, fenced := ideaGenerationFence(ctx, candidate.project)
	if !fenced {
		return candidate, ErrLeased
	}
	if status != "generated" || !activeIdeaRun(runStatus) || content == "" || candidate.fingerprint == "" {
		return candidate, ErrConflict
	}
	var frozen model.Direction
	if err := json.Unmarshal([]byte(content), &frozen); err != nil {
		return candidate, err
	}
	if frozen.ID != id || frozen.ProjectID != candidate.project || frozen.Category != direction ||
		model.Fingerprint([]byte(content)) != candidate.fingerprint {
		return candidate, ErrConflict
	}
	candidate.fence = fence
	return candidate, nil
}

func validateSimilarityMatch(ctx context.Context, tx *sql.Tx, candidate localSimilarityCandidate, id string, score float64, matchID string) error {
	if matchID == "" {
		if score >= ideaCandidateSimilarityCutoff {
			return ErrConflict
		}
		return nil
	}
	exists, err := similarityMatchExists(ctx, tx, matchID, candidate.project, candidate.runID, id)
	if err != nil {
		return err
	}
	if !exists {
		return ErrConflict
	}
	return nil
}

func ideaGenerationFence(ctx context.Context, project string) (Lease, bool) {
	fences, _ := ctx.Value(leaseFenceKey{}).([]leaseFence)
	want := "generation:" + project
	for _, fence := range fences {
		if fence.key == want {
			return fence.lease, true
		}
	}
	return Lease{}, false
}

func similarityMatchExists(ctx context.Context, tx *sql.Tx, matchID, project, runID, candidateID string) (bool, error) {
	var exists bool
	err := tx.QueryRowContext(ctx, `
		SELECT EXISTS(
			SELECT 1 FROM resources WHERE kind='ideas' AND id=? AND json_extract(data,'$.project_id')=?
			UNION SELECT 1 FROM proposals WHERE id=? AND project_id=?
			UNION SELECT 1 FROM idea_candidates c JOIN ideation_runs r ON r.run_id=c.run_id
			  WHERE c.candidate_id=? AND c.candidate_id<>? AND c.status='generated' AND r.project_id=? AND r.run_id=?
		)`, matchID, project, matchID, project, matchID, candidateID, project, runID).Scan(&exists)
	return exists, err
}

func ideaHistoryFingerprint(ctx context.Context, tx *sql.Tx, project, runID string) (fingerprint string, err error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT 'proposal',p.id,p.data FROM proposals p
		WHERE p.project_id=? AND NOT EXISTS (
			SELECT 1 FROM idea_candidates c JOIN ideation_runs r ON r.run_id=c.run_id
			WHERE c.candidate_id=p.id AND r.run_id=?
		)
		UNION ALL
		SELECT 'idea',r.id,r.data FROM resources r
		WHERE r.kind='ideas' AND json_extract(r.data,'$.project_id')=? AND NOT EXISTS (
			SELECT 1 FROM idea_candidates c JOIN ideation_runs ir ON ir.run_id=c.run_id
			WHERE c.candidate_id=r.id AND ir.run_id=?
		)
		ORDER BY 1,2`, project, runID, project, runID)
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	hash := sha256.New()
	for rows.Next() {
		var kind, id, content string
		if err := rows.Scan(&kind, &id, &content); err != nil {
			return "", err
		}
		if _, err := fmt.Fprintf(hash, "%s\x00%s\x00%s\n", kind, id, content); err != nil {
			return "", err
		}
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", hash.Sum(nil)), nil
}

func activeIdeaRun(status string) bool { return status == "running" || status == "queued" }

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
	var run, direction, state, project, runStatus, candidateFingerprint, content, storedReason string
	if err := tx.QueryRowContext(ctx, "SELECT c.run_id,c.direction,c.status,r.project_id,r.status,c.fingerprint,c.content,c.reason FROM idea_candidates c JOIN ideation_runs r ON r.run_id=c.run_id WHERE c.candidate_id=?", id).Scan(&run, &direction, &state, &project, &runStatus, &candidateFingerprint, &content, &storedReason); err != nil {
		return false, err
	}
	if !candidateCanComplete(state, runStatus) {
		return false, ErrConflict
	}
	if idea == nil {
		return rejectIdeaCandidateTx(ctx, tx, id, reason)
	}
	if !ideaCandidateIdentityMatches(*idea, id, project, run, direction) {
		return false, ErrConflict
	}
	completion := ideaCandidateCompletion{
		id: id, project: project, run: run, state: state,
		fingerprint: candidateFingerprint, content: content, reason: storedReason,
	}
	return publishGeneratedIdeaCandidateTx(ctx, tx, completion, *idea)
}

func candidateCanComplete(state, runStatus string) bool {
	return (state == "generating" || state == "generated") && activeIdeaRun(runStatus)
}

func rejectIdeaCandidateTx(ctx context.Context, tx *sql.Tx, id, reason string) (bool, error) {
	if reason == "" {
		return false, ErrConflict
	}
	_, err := tx.ExecContext(ctx, "UPDATE idea_candidates SET status='rejected',reason=? WHERE candidate_id=?", reason, id)
	return false, err
}

func ideaCandidateIdentityMatches(idea model.Idea, id, project, run, direction string) bool {
	return idea.ID == id && idea.ProjectID == project && idea.RunID == run && idea.Direction == direction
}

type ideaCandidateCompletion struct {
	id, project, run, state, fingerprint, content, reason string
}

func publishGeneratedIdeaCandidateTx(ctx context.Context, tx *sql.Tx, completion ideaCandidateCompletion, idea model.Idea) (bool, error) {
	candidate, similarity, err := validateLocalIdeaSimilarity(completion.reason, completion.fingerprint, completion.content)
	if err != nil || completion.state != "generated" || !ideaMatchesGeneratedCandidate(idea, candidate) {
		return false, ErrConflict
	}
	if err := validateSimilarityReceiptContext(ctx, tx, completion.id, completion.project, completion.run, similarity); err != nil {
		return false, err
	}
	if similarity.SkippedReason != "" {
		installed, err := minilm.Installed()
		if err != nil || installed {
			return false, ErrConflict
		}
	}
	if similarity.SkippedReason == "" && *similarity.MaximumScore >= similarity.Cutoff {
		_, err := tx.ExecContext(ctx, "UPDATE idea_candidates SET status='rejected' WHERE candidate_id=? AND status='generated'", completion.id)
		return false, err
	}
	if err := checkIdeationDraftLimit(ctx, tx, completion.project); err != nil {
		return false, err
	}
	fingerprint := model.ProposalFingerprint(completion.project, idea.Why, idea.Mechanism, idea.Components)
	outcome, err := compareIdeaCandidate(ctx, tx, idea, fingerprint)
	if err != nil {
		return false, err
	}
	if outcome == "duplicate" {
		_, err := tx.ExecContext(ctx, "UPDATE idea_candidates SET status='rejected',fingerprint=?,reason='exact fingerprint matches an earlier project proposal' WHERE candidate_id=?", fingerprint, completion.id)
		return false, err
	}
	draft := idea
	draft.NoveltyMethod, draft.NoveltyOutcome = model.IdeaExactFingerprintMethod, outcome
	return saveAcceptedIdeaCandidate(ctx, tx, draft)
}

func validateSimilarityReceiptContext(ctx context.Context, tx *sql.Tx, id, project, run string, receipt ideaCandidateSimilarity) error {
	fence, fenced := ideaGenerationFence(ctx, project)
	if !fenced {
		return ErrLeased
	}
	if fence.Fence != receipt.LeaseFence {
		return ErrConflict
	}
	if receipt.MatchID != "" {
		valid, err := similarityMatchExists(ctx, tx, receipt.MatchID, project, run, id)
		if err != nil || !valid {
			return ErrConflict
		}
	}
	historyFingerprint, err := ideaHistoryFingerprint(ctx, tx, project, run)
	if err != nil {
		return err
	}
	if historyFingerprint != receipt.HistoryFingerprint {
		return ErrConflict
	}
	return nil
}

func validateLocalIdeaSimilarity(reason, candidateFingerprint, content string) (model.Direction, ideaCandidateSimilarity, error) {
	var candidate model.Direction
	var receipt ideaCandidateSimilarity
	if candidateFingerprint == "" || content == "" || !strings.HasPrefix(reason, ideaCandidateSimilarityPrefix) {
		return candidate, receipt, ErrConflict
	}
	if err := json.Unmarshal([]byte(content), &candidate); err != nil {
		return candidate, receipt, err
	}
	if err := json.Unmarshal([]byte(strings.TrimPrefix(reason, ideaCandidateSimilarityPrefix)), &receipt); err != nil {
		return candidate, receipt, err
	}
	if model.Fingerprint([]byte(content)) != candidateFingerprint || receipt.CandidateFingerprint != candidateFingerprint ||
		receipt.Version != 1 || receipt.Method != ideaCandidateSimilarityMethod || receipt.Cutoff != ideaCandidateSimilarityCutoff ||
		receipt.LeaseFence <= 0 || receipt.HistoryFingerprint == "" ||
		(receipt.SkippedReason != "" && (receipt.SkippedReason != ideaCandidateSimilaritySkippedReason || receipt.MatchID != "" || receipt.MaximumScore != nil)) ||
		(receipt.SkippedReason == "" && (receipt.MaximumScore == nil || math.IsNaN(*receipt.MaximumScore) || math.IsInf(*receipt.MaximumScore, 0) || *receipt.MaximumScore < -1 || *receipt.MaximumScore > 1 || (*receipt.MaximumScore >= receipt.Cutoff && receipt.MatchID == ""))) {
		return model.Direction{}, ideaCandidateSimilarity{}, ErrConflict
	}
	return candidate, receipt, nil
}

func ideaMatchesGeneratedCandidate(idea model.Idea, candidate model.Direction) bool {
	fields := model.IdeaDraft{What: candidate.Title, Why: candidate.Problem, Where: strings.Join(candidate.Components, ", "), HowItHelps: candidate.Description}
	if candidate.IdeaFields != nil {
		fields = *candidate.IdeaFields
	}
	return idea.Title == candidate.Title && idea.What == fields.What && idea.Why == fields.Why &&
		idea.Where == fields.Where && idea.HowItHelps == fields.HowItHelps && idea.Mechanism == candidate.Mechanism &&
		idea.PredecessorID == candidate.PredecessorID && idea.RevisitReason == candidate.RevisitReason &&
		reflect.DeepEqual(idea.Components, candidate.Components)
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
	data, err := withIdeaTag(data, idea.ID)
	if err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE idea_candidates SET status='accepted',fingerprint=?,content=? WHERE candidate_id=?", saved.Fingerprint, string(data), idea.ID); err != nil {
		return false, err
	}
	_, err = tx.ExecContext(ctx, "UPDATE ideation_directions SET status='completed',idea_id=?,error_reason='' WHERE run_id=? AND direction=?", idea.ID, idea.RunID, idea.Direction)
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
	if err == nil {
		raw, err = withIdeaTag(raw, id)
	}
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE idea_candidates SET status='generated',fingerprint=?,content=? WHERE candidate_id=?", model.Fingerprint(raw), string(raw), id); err != nil {
		return err
	}
	return nil
}

// GeneratedCandidateIDs returns frozen outputs that can be validated without another generation.
func (s *Store) GeneratedCandidateIDs(ctx context.Context, runID string) (map[string]string, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT direction,candidate_id FROM idea_candidates WHERE run_id=? AND status='generated'", runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := map[string]string{}
	for rows.Next() {
		var direction, id string
		if err := rows.Scan(&direction, &id); err != nil {
			return nil, err
		}
		ids[direction] = id
	}
	return ids, rows.Err()
}
