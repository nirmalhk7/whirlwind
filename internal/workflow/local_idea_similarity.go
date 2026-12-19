package workflow

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"unicode/utf8"

	ctxengine "whirlwind/internal/context"
	"whirlwind/internal/minilm"
	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

const (
	localIdeaSimilarityCutoff = 0.75
	localIdeaSimilarityBatch  = 32
	localIdeaSimilarityText   = 32 * 1024
)

type localIdeaHistoryEntry struct {
	id   string
	text string
}

type preparedIdeaCandidate struct {
	direction model.Direction
	text      string
}

type pendingLocalSimilarityReceipt struct {
	id      string
	score   float64
	matchID string
}

type localSimilarityMatchSet struct {
	vectors        [][]float64
	history        []localIdeaHistoryEntry
	historyStart   int
	siblings       []model.Direction
	siblingsStart  int
	accepted       []model.Direction
	acceptedVector [][]float64
}

func (e *Engine) filterDirectionCandidates(ctx context.Context, request directionGenerationRequest, directions []model.Direction, state candidateValidationState) ([]model.Direction, error) {
	prepared, err := e.prepareLocalSimilarityCandidates(ctx, request, directions, state)
	if err != nil {
		return nil, err
	}
	if len(prepared) == 0 {
		return []model.Direction{}, nil
	}
	if e.IdeaEmbedder == nil {
		installed, err := minilm.Installed()
		if err != nil {
			return nil, fmt.Errorf("check required local similarity model %s: %w", minilm.ModelID, err)
		}
		if !installed {
			return e.acceptWithoutLocalSimilarity(ctx, request, prepared, state)
		}
	}
	history, err := e.localIdeaHistory(ctx, request.project.ID, request.candidateIDs)
	if err != nil {
		return nil, fmt.Errorf("load local similarity history: %w", err)
	}
	texts := localSimilarityBatchTexts(prepared, history, state.accepted)
	vectors, err := e.embedLocalIdeaTexts(ctx, texts)
	if err != nil {
		return nil, fmt.Errorf("required local similarity check using %s failed: %w", minilm.ModelID, err)
	}
	if err := validateLocalIdeaVectors(vectors, len(texts)); err != nil {
		return nil, fmt.Errorf("required local similarity check using %s failed: %w", minilm.ModelID, err)
	}
	return e.applyLocalSimilarityResults(ctx, request, prepared, history, state, vectors)
}

func (e *Engine) acceptWithoutLocalSimilarity(ctx context.Context, request directionGenerationRequest, prepared []preparedIdeaCandidate, state candidateValidationState) ([]model.Direction, error) {
	accepted := make([]model.Direction, 0, len(prepared))
	for _, item := range prepared {
		if err := e.recordSkippedLocalSimilarity(ctx, request, item.direction); err != nil {
			return nil, err
		}
		state.categories[item.direction.Category] = true
		accepted = append(accepted, item.direction)
	}
	return accepted, nil
}

func (e *Engine) recordSkippedLocalSimilarity(ctx context.Context, request directionGenerationRequest, candidate model.Direction) error {
	candidateID := request.candidateIDs[candidate.Category]
	if candidateID == "" {
		return nil
	}
	if err := e.Store.RecordLocalIdeaSimilaritySkipped(ctx, candidateID); err != nil {
		return fmt.Errorf("record skipped local similarity check for generated candidate: %w", err)
	}
	return nil
}

func (e *Engine) prepareLocalSimilarityCandidates(ctx context.Context, request directionGenerationRequest, directions []model.Direction, state candidateValidationState) ([]preparedIdeaCandidate, error) {
	prepared := make([]preparedIdeaCandidate, 0, len(directions))
	preparedCategories := make(map[string]bool)
	for _, candidate := range directions {
		candidate.ProjectID = request.project.ID
		candidate.Status = "proposed"
		candidate.Selected = false
		candidate.TaskID = ""
		candidate.RejectionReason = ""
		candidate.DeferralReason = ""
		if candidate.ID == "" {
			candidate.ID = model.NewIdeaID()
		}
		if preparedCategories[candidate.Category] {
			if err := e.rejectDuplicateCandidate(ctx, candidate, "category already has an accepted proposal", state.accepted); err != nil {
				return nil, err
			}
			continue
		}
		candidate, reason, err := e.directionRejectionReason(ctx, request, candidate, state)
		if err != nil {
			return nil, err
		}
		if reason != "" {
			if err := e.rejectDuplicateCandidate(ctx, candidate, reason, state.accepted); err != nil {
				return nil, err
			}
			continue
		}
		preparedCategories[candidate.Category] = true
		prepared = append(prepared, preparedIdeaCandidate{direction: candidate, text: directionSimilarityText(candidate)})
	}
	return prepared, nil
}

func localSimilarityBatchTexts(prepared []preparedIdeaCandidate, history []localIdeaHistoryEntry, accepted []model.Direction) []string {
	texts := make([]string, 0, len(prepared)+len(history)+len(accepted))
	for _, candidate := range prepared {
		texts = append(texts, candidate.text)
	}
	for _, prior := range history {
		texts = append(texts, prior.text)
	}
	for _, prior := range accepted {
		texts = append(texts, directionSimilarityText(prior))
	}
	return texts
}

func (e *Engine) applyLocalSimilarityResults(ctx context.Context, request directionGenerationRequest, prepared []preparedIdeaCandidate, history []localIdeaHistoryEntry, state candidateValidationState, vectors [][]float64) ([]model.Direction, error) {
	accepted := make([]model.Direction, 0, len(prepared))
	acceptedVectors := make([][]float64, 0, len(prepared))
	receipts := make([]pendingLocalSimilarityReceipt, 0, len(prepared))
	historyStart := len(prepared)
	siblingsStart := historyStart + len(history)
	matches := localSimilarityMatchSet{
		vectors: vectors, history: history, historyStart: historyStart,
		siblings: state.accepted, siblingsStart: siblingsStart,
	}
	for index, item := range prepared {
		candidate := item.direction
		occupied, err := e.rejectOccupiedLocalSimilarityCategory(ctx, candidate, state)
		if err != nil {
			return nil, err
		}
		if occupied {
			continue
		}
		matches.accepted = accepted
		matches.acceptedVector = acceptedVectors
		best, matchID := bestLocalSimilarityMatch(index, matches)
		candidateID := request.candidateIDs[candidate.Category]
		if candidateID != "" {
			receipts = append(receipts, pendingLocalSimilarityReceipt{id: candidateID, score: best, matchID: matchID})
		}
		if best >= localIdeaSimilarityCutoff {
			reason := fmt.Sprintf("local cosine similarity %.3f meets duplicate cutoff with prior idea %s", best, matchID)
			if err := e.rejectDuplicateCandidate(ctx, candidate, reason, state.accepted); err != nil {
				return nil, err
			}
			continue
		}
		state.categories[candidate.Category] = true
		accepted = append(accepted, candidate)
		acceptedVectors = append(acceptedVectors, vectors[index])
	}
	// Rejection history is written during filtering. Bind publication receipts
	// only after every batch rejection has reached durable project history.
	if err := e.recordLocalSimilarityReceipts(ctx, receipts); err != nil {
		return nil, err
	}
	return accepted, nil
}

func (e *Engine) rejectOccupiedLocalSimilarityCategory(ctx context.Context, candidate model.Direction, state candidateValidationState) (bool, error) {
	if !state.categories[candidate.Category] {
		return false, nil
	}
	if err := e.rejectDuplicateCandidate(ctx, candidate, "category already has an accepted proposal", state.accepted); err != nil {
		return true, err
	}
	return true, nil
}

func bestLocalSimilarityMatch(index int, matches localSimilarityMatchSet) (float64, string) {
	best, matchID := -2.0, ""
	for historyIndex, prior := range matches.history {
		best, matchID = chooseLocalSimilarityMatch(best, matchID, cosineSimilarity(matches.vectors[index], matches.vectors[matches.historyStart+historyIndex]), prior.id)
	}
	for priorIndex, prior := range matches.siblings {
		best, matchID = chooseLocalSimilarityMatch(best, matchID, cosineSimilarity(matches.vectors[index], matches.vectors[matches.siblingsStart+priorIndex]), prior.ID)
	}
	for priorIndex, prior := range matches.acceptedVector {
		best, matchID = chooseLocalSimilarityMatch(best, matchID, cosineSimilarity(matches.vectors[index], prior), matches.accepted[priorIndex].ID)
	}
	if best < -1 {
		return 0, ""
	}
	return best, matchID
}

func chooseLocalSimilarityMatch(best float64, matchID string, score float64, candidateID string) (float64, string) {
	if score > best {
		return score, candidateID
	}
	return best, matchID
}

func (e *Engine) recordLocalSimilarityReceipts(ctx context.Context, receipts []pendingLocalSimilarityReceipt) error {
	for _, receipt := range receipts {
		if err := e.Store.RecordLocalIdeaSimilarity(ctx, receipt.id, receipt.score, receipt.matchID); err != nil {
			return fmt.Errorf("record local similarity result for generated candidate: %w", err)
		}
	}
	return nil
}

func (e *Engine) localIdeaHistory(ctx context.Context, projectID string, reserved map[string]string) ([]localIdeaHistoryEntry, error) {
	entries, err := e.localIdeaEntries(ctx, projectID, reserved)
	if err != nil {
		return nil, err
	}
	proposals, err := e.Store.CompleteProposalHistory(ctx, projectID)
	if err != nil {
		return nil, err
	}
	entries = mergeProposalEntries(entries, proposals, reserved)
	return sortIdeaEntries(entries), nil
}

func (e *Engine) localIdeaEntries(ctx context.Context, projectID string, reserved map[string]string) (map[string]localIdeaHistoryEntry, error) {
	reservedIDs := make(map[string]bool, len(reserved))
	for _, id := range reserved {
		reservedIDs[id] = true
	}
	entries := make(map[string]localIdeaHistoryEntry)
	ideas, err := e.Store.List(ctx, "ideas")
	if err != nil {
		return nil, err
	}
	for _, record := range ideas {
		idea, err := store.Decode[model.Idea](record)
		if err != nil {
			return nil, err
		}
		if idea.ProjectID != projectID || idea.ID == "" || reservedIDs[idea.ID] {
			continue
		}
		if text := ideaSimilarityText(idea); text != "" {
			entries[idea.ID] = localIdeaHistoryEntry{id: idea.ID, text: text}
		}
	}
	return entries, nil
}

func mergeProposalEntries(entries map[string]localIdeaHistoryEntry, proposals []model.Proposal, reserved map[string]string) map[string]localIdeaHistoryEntry {
	reservedIDs := make(map[string]bool, len(reserved))
	for _, id := range reserved {
		reservedIDs[id] = true
	}
	for _, proposal := range proposals {
		if proposal.ID == "" || entries[proposal.ID].id != "" || reservedIDs[proposal.ID] || strings.HasPrefix(proposal.RejectionReason, implementationAssessmentNeedsRepairReason) {
			continue
		}
		if text := proposalSimilarityText(proposal); text != "" {
			entries[proposal.ID] = localIdeaHistoryEntry{id: proposal.ID, text: text}
		}
	}
	return entries
}

func sortIdeaEntries(entries map[string]localIdeaHistoryEntry) []localIdeaHistoryEntry {
	ids := make([]string, 0, len(entries))
	for id := range entries {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	history := make([]localIdeaHistoryEntry, 0, len(ids))
	for _, id := range ids {
		history = append(history, entries[id])
	}
	return history
}

func (e *Engine) embedLocalIdeaTexts(ctx context.Context, texts []string) ([][]float64, error) {
	embed := e.IdeaEmbedder
	if embed == nil {
		embed = minilm.Embed
	}
	vectors := make([][]float64, 0, len(texts))
	for start := 0; start < len(texts); start += localIdeaSimilarityBatch {
		end := min(start+localIdeaSimilarityBatch, len(texts))
		batch, err := embed(ctx, texts[start:end])
		if err != nil {
			return nil, err
		}
		vectors = append(vectors, batch...)
	}
	return vectors, nil
}

func validateLocalIdeaVectors(vectors [][]float64, count int) error {
	if len(vectors) != count {
		return fmt.Errorf("vector count mismatch: got %d, want %d", len(vectors), count)
	}
	for index, vector := range vectors {
		if len(vector) != 384 {
			return fmt.Errorf("vector %d has %d dimensions, want 384", index, len(vector))
		}
		var norm float64
		for _, value := range vector {
			if math.IsNaN(value) || math.IsInf(value, 0) {
				return fmt.Errorf("vector %d contains a non-finite value", index)
			}
			norm += value * value
		}
		if norm == 0 || math.IsInf(norm, 0) {
			return fmt.Errorf("vector %d has zero or invalid norm", index)
		}
	}
	return nil
}

func cosineSimilarity(left, right []float64) float64 {
	score := ctxengine.Cosine(left, right)
	return max(-1, min(score, 1))
}

func directionSimilarityText(direction model.Direction) string {
	fields := direction.IdeaFields
	what, why, where, how := direction.Title, direction.Problem, strings.Join(direction.Components, ", "), direction.Description
	if fields != nil {
		if fields.What != "" {
			what = fields.What
		}
		if fields.Why != "" {
			why = fields.Why
		}
		if fields.Where != "" {
			where = fields.Where
		}
		if fields.HowItHelps != "" {
			how = fields.HowItHelps
		}
	}
	return boundedLocalIdeaText(what, why, where, how, direction.Mechanism)
}

func ideaSimilarityText(idea model.Idea) string {
	what, why, where, how := idea.What, idea.Why, idea.Where, idea.HowItHelps
	if what == "" {
		what = idea.Title
	}
	if where == "" {
		where = strings.Join(idea.Components, ", ")
	}
	return boundedLocalIdeaText(what, why, where, how, idea.Mechanism)
}

func proposalSimilarityText(proposal model.Proposal) string {
	what, why, where, how := proposal.Title, proposal.Problem, strings.Join(proposal.Components, ", "), proposal.Description
	if proposal.IdeaFields != nil {
		if proposal.IdeaFields.What != "" {
			what = proposal.IdeaFields.What
		}
		if proposal.IdeaFields.Why != "" {
			why = proposal.IdeaFields.Why
		}
		if proposal.IdeaFields.Where != "" {
			where = proposal.IdeaFields.Where
		}
		if proposal.IdeaFields.HowItHelps != "" {
			how = proposal.IdeaFields.HowItHelps
		}
	}
	return boundedLocalIdeaText(what, why, where, how, proposal.Mechanism)
}

func boundedLocalIdeaText(fields ...string) string {
	labels := []string{"What: ", "Why: ", "Where: ", "How: ", "Mechanism: "}
	var builder strings.Builder
	for index, field := range fields {
		if strings.TrimSpace(field) == "" {
			continue
		}
		if builder.Len() > 0 {
			builder.WriteByte('\n')
		}
		builder.WriteString(labels[min(index, len(labels)-1)])
		builder.WriteString(strings.TrimSpace(field))
	}
	text := builder.String()
	if len(text) > localIdeaSimilarityText {
		text = text[:localIdeaSimilarityText]
		for !utf8.ValidString(text) {
			text = text[:len(text)-1]
		}
	}
	return strings.TrimSpace(text)
}
