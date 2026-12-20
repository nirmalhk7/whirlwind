package workflow

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"whirlwind/internal/model"
	"whirlwind/internal/provider"
	"whirlwind/internal/store"
)

var errIncompleteIdeation = errors.New("ideation incomplete")

func (e *Engine) generateAndSaveIdeation(ctx context.Context, p model.Project, day string) error {
	prompt, previous, snapshot, _, err := e.prepareDiscovery(WithFreshDiscovery(ctx, true), p)
	if err != nil {
		if errors.Is(err, errIdeationHistoryBudget) {
			return e.pauseFailedIdeation(ctx, p, day, err)
		}
		return err
	}
	if err := e.validateIdeationRunIdentity(ctx, p, snapshot.Commit); err != nil {
		return err
	}
	directions, err := e.generateDirections(ctx, p, prompt, previous, snapshot)
	if err == nil && len(directions) == 0 {
		if err := e.Store.SaveEmptyIdeationSlot(ctx, p.ID, day, ideationScheduleSlot(ctx, day)); err != nil {
			return err
		}
		return e.saveDiscoverySnapshot(ctx, p.ID, snapshot)
	}
	if err != nil && len(directions) == 0 && !errors.Is(err, errIncompleteIdeation) {
		if errors.Is(err, store.ErrIdeationDraftLimit) {
			return err
		}
		return e.pauseFailedIdeation(ctx, p, day, err)
	}
	for n := range directions {
		d := &directions[n]
		d.Rank = n + 1
		if d.ID == "" {
			d.ID = model.NewIdeaID()
		}
		d.ProjectID = p.ID
		d.Day = day
	}
	saveErr := e.saveGeneratedDirections(ctx, p, day, directions, snapshot, errors.Is(err, store.ErrIdeationDraftLimit))
	if err != nil {
		// An interruption remains a run error even when useful ideas survived.
		if errors.Is(saveErr, errIncompleteIdeation) {
			return err
		}
		return errors.Join(err, saveErr)
	}
	return saveErr
}

func (e *Engine) pauseFailedIdeation(ctx context.Context, project model.Project, day string, failure error) error {
	if err := e.Store.SaveDirectionsForSlot(ctx, project.ID, day, ideationScheduleSlot(ctx, day), nil); err != nil {
		return errors.Join(failure, err)
	}
	message := fmt.Sprintf("%s: ideation paused before a complete result; retry or update the Ideation ACP queue: %v", project.Name, failure)
	return errors.Join(failure, e.Store.Notify(ctx, "", "ideation_paused", message))
}

func (e *Engine) saveGeneratedDirections(ctx context.Context, p model.Project, day string, directions []model.Direction, snapshot discoverySnapshot, atDraftLimit bool) error {
	if err := e.Store.SaveDirectionsForSlot(ctx, p.ID, day, ideationScheduleSlot(ctx, day), directions); err != nil {
		return err
	}
	if err := e.notifyGeneratedDirections(ctx, p, directions, atDraftLimit); err != nil {
		return err
	}
	if err := e.saveDiscoverySnapshot(ctx, p.ID, snapshot); err != nil {
		return err
	}
	if missing := missingDirectionCategories(directions); len(missing) > 0 {
		return fmt.Errorf("%w: no worthwhile new direction for categories: %s", errIncompleteIdeation, strings.Join(missing, ", "))
	}
	return validateCompleteDirections(directions)
}

func (e *Engine) notifyGeneratedDirections(ctx context.Context, project model.Project, directions []model.Direction, atDraftLimit bool) error {
	if len(directions) == 0 {
		return nil
	}
	message := fmt.Sprintf("%s: %d evidence-backed ideas await your selection", project.Name, len(directions))
	if missing := missingDirectionCategories(directions); len(missing) > 0 {
		noun := "ideas"
		if len(directions) == 1 {
			noun = "idea"
		}
		if atDraftLimit {
			message = fmt.Sprintf("%s: Ideation saved %d new %s before reaching the draft limit.", project.Name, len(directions), noun)
		} else {
			message = fmt.Sprintf("%s: partial ideation saved %d evidence-backed %s; no qualifying idea for %s", project.Name, len(directions), noun, strings.Join(missing, ", "))
		}
	}
	return e.Store.Notify(ctx, "", "ideas_ready", message)
}

func (e *Engine) generateDirections(ctx context.Context, p model.Project, prompt string, previous []model.Direction, snapshot discoverySnapshot) ([]model.Direction, error) {
	var err error
	ctx, err = e.withDurableIdeationHistoryBudget(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	maxAttempts := e.settings(ctx).Ideation.NoveltyRepairAttempts
	if operationID(ctx) != "" {
		maxAttempts = e.settings(ctx).Ideation.generationAttempts()
	}
	if maxAttempts <= 0 {
		maxAttempts = 5
	}
	request := newDirectionGenerationRequest(ctx, p, prompt, previous, snapshot)
	return e.runDirectionRepairs(ctx, request, maxAttempts)
}

func newDirectionGenerationRequest(ctx context.Context, project model.Project, prompt string, previous []model.Direction, snapshot discoverySnapshot) directionGenerationRequest {
	snapshotID := snapshot.Fingerprint
	if snapshotID == "" {
		snapshotID = model.Fingerprint([]byte(prompt))
	}
	budgetTaskID := ideationPrefix + project.ID + ":" + snapshotID[:12]
	if operation := operationID(ctx); operation != "" {
		budgetTaskID = ideationPrefix + project.ID + ":" + operation
	}
	runID := operationID(ctx)
	if runID == "" {
		runID = store.ID()
	}
	return directionGenerationRequest{project: project, prompt: prompt, previous: previous, snapshot: snapshot, runID: runID, budgetTaskID: budgetTaskID}
}

func (e *Engine) runDirectionRepairs(ctx context.Context, request directionGenerationRequest, maxAttempts int) ([]model.Direction, error) {
	accepted, err := e.acceptedDirectionRepairs(ctx, request)
	if err != nil {
		return nil, err
	}
	return e.repairDirections(ctx, request, accepted, maxAttempts)
}

func (e *Engine) acceptedDirectionRepairs(ctx context.Context, request directionGenerationRequest) ([]model.Direction, error) {
	if operationID(ctx) == "" {
		return []model.Direction{}, nil
	}
	return e.acceptedRunDirections(ctx, request.runID)
}

func (e *Engine) repairDirections(ctx context.Context, request directionGenerationRequest, accepted []model.Direction, maxAttempts int) ([]model.Direction, error) {
	var rejected error
	var repeated bool
	for attempt := 0; attempt < maxAttempts && len(missingDirectionCategories(accepted)) != 0; attempt++ {
		if err := e.Store.CheckIdeationDraftLimit(ctx, request.project.ID); err != nil {
			return accepted, err
		}
		request.accepted = accepted
		request.attempt = attempt
		if err := e.reserveRepairCandidates(ctx, &request); err != nil {
			if exhaustedCandidateAllowance(err) || repeated && errors.Is(err, errIdeationHistoryBudget) {
				break
			}
			return accepted, err
		}
		candidates, nextRejection, done, err := e.runDirectionRepairAttempt(ctx, request, rejected)
		if errors.Is(err, errIdeationHistoryBudget) && repeated {
			break
		}
		if err != nil {
			return accepted, err
		}
		batch, err := e.screenAndPublishDirections(ctx, request, candidates, nextRejection, done)
		if errors.Is(err, store.ErrIdeationDraftLimit) {
			return batch.directions, err
		}
		if err != nil {
			return accepted, err
		}
		if batch.duplicate {
			repeated = true
			batch.done = false
			batch.rejection = errors.New("an exact fingerprint matched earlier project history")
		}
		if len(batch.directions) >= len(accepted) {
			accepted = batch.directions
		}
		if batch.done {
			return accepted, nil
		}
		rejected = batch.rejection
	}
	if errors.Is(rejected, ErrMalformedRoleOutput) {
		return accepted, rejected
	}
	if len(accepted) == 0 {
		return nil, fmt.Errorf("%w: no worthwhile new direction for categories: %s", errIncompleteIdeation, strings.Join(missingDirectionCategories(nil), ", "))
	}
	return accepted, nil
}

type directionPublication struct {
	directions []model.Direction
	rejection  error
	done       bool
	duplicate  bool
}

func (e *Engine) screenAndPublishDirections(ctx context.Context, request directionGenerationRequest, candidates []model.Direction, rejected error, done bool) (directionPublication, error) {
	// Model calls can overlap. Keep the history read, local similarity receipt,
	// and publication under one project fence so a new draft cannot slip between them.
	ctx, release, err := e.claimIdeaPublication(ctx, request.project.ID)
	if err != nil {
		return directionPublication{}, err
	}
	defer release()
	directions := request.accepted
	if len(candidates) > 0 || (!done && rejected == nil) {
		var validated bool
		directions, rejected, validated, err = e.validateDirectionAttempt(ctx, request, candidates)
		if err != nil {
			return directionPublication{}, err
		}
		done = done || validated
	}
	published, err := e.publishDirectionCandidates(ctx, request, directions)
	return directionPublication{directions: published, rejection: rejected, done: done, duplicate: len(published) < len(directions)}, err
}

func (e *Engine) claimIdeaPublication(ctx context.Context, project string) (context.Context, func(), error) {
	key := "generation:" + project
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		lease, err := e.Store.Claim(ctx, key, e.owner, time.Minute)
		if err == nil {
			fenced, cancel := context.WithCancel(store.WithLeaseFence(ctx, key, lease))
			e.renewLease(fenced, cancel, key, lease.Fence, nil)
			return fenced, func() {
				cancel()
				_ = e.Store.Release(context.Background(), key, e.owner, lease.Fence)
			}, nil
		}
		if !errors.Is(err, store.ErrLeased) {
			return ctx, nil, err
		}
		select {
		case <-ctx.Done():
			return ctx, nil, ctx.Err()
		case <-ticker.C:
		}
	}
}

func (e *Engine) reserveRepairCandidates(ctx context.Context, request *directionGenerationRequest) error {
	durable := operationID(ctx) != ""
	if durable && request.attempt == 0 {
		ids, err := e.Store.GeneratedCandidateIDs(ctx, request.runID)
		if err != nil {
			return err
		}
		if len(ids) > 0 {
			request.candidateIDs = ids
			return nil
		}
	}
	if budget := historyBudgetFrom(ctx); budget != nil {
		if err := budget.check(request.snapshot.HistoryContextBytes + request.snapshot.PlanContextBytes); err != nil {
			return err
		}
	}
	if !durable {
		return nil
	}
	var err error
	request.candidateIDs, err = e.reserveDirectionCandidates(ctx, request.runID, request.accepted)
	return err
}

func (e *Engine) runDirectionRepairAttempt(ctx context.Context, request directionGenerationRequest, rejected error) ([]model.Direction, error, bool, error) {
	scratch, cleanup, err := e.ideationWorktree(ctx, request.project, request.snapshot.Commit, request.runID, "generator", request.attempt)
	if err != nil {
		return nil, rejected, false, err
	}
	defer cleanup()
	request.scratch = scratch
	return e.generateDirectionAttempt(ctx, request, rejected)
}

type directionGenerationRequest struct {
	project      model.Project
	prompt       string
	previous     []model.Direction
	snapshot     discoverySnapshot
	runID        string
	scratch      string
	budgetTaskID string
	accepted     []model.Direction
	attempt      int
	candidateIDs map[string]string
}

func (e *Engine) generateDirectionAttempt(ctx context.Context, request directionGenerationRequest, rejected error) ([]model.Direction, error, bool, error) {
	recovered, pending, err := e.loadReservedDirectionCandidates(ctx, request.candidateIDs)
	if err != nil {
		return nil, nil, false, err
	}
	durable := operationID(ctx) != ""
	if durable && len(pending) == 0 {
		return recovered, nil, false, nil
	}
	if budget := historyBudgetFrom(ctx); budget != nil {
		if err := budget.consume(request.snapshot.HistoryContextBytes + request.snapshot.PlanContextBytes); err != nil {
			return nil, rejected, false, err
		}
	}
	history, err := e.writeCompleteIdeationHistory(ctx, request.project.ID, request.scratch)
	if err != nil {
		return nil, nil, false, err
	}
	var tags []string
	for _, category := range directionCategories {
		if id := pending[category]; id != "" {
			tags = append(tags, model.IdeaCRC32(id))
		}
	}
	run := &agentRun{
		Engine:              e,
		project:             request.project,
		task:                model.ExecutionPlan{ID: request.budgetTaskID, ProjectID: request.project.ID, Stage: "discovery", Issue: model.Issue{Title: "innovation"}},
		input:               provider.Input{IdeaCRC32s: tags, Role: "ideate", Purpose: "generation", CWD: request.scratch, Prompt: request.generationPrompt(durable, pending, rejected) + history, ReadOnly: true},
		ideationMemoryQuery: request.snapshot.memoryQuery,
	}
	out, err := run.execute(ctx)
	if errors.Is(err, ErrMalformedRoleOutput) && !terminalPersistenceFailure(err) {
		if len(recovered) > 0 {
			return recovered, nil, false, nil
		}
		return nil, err, false, nil
	}
	if err != nil {
		return nil, nil, false, err
	}
	directions, err := decodeGeneratedIdeas(out.Text)
	if err != nil {
		if len(recovered) > 0 {
			return recovered, nil, false, nil
		}
		return nil, err, false, nil
	}
	if len(directions) == 0 {
		return recovered, nil, true, nil
	}
	if durable {
		directions = reservedDirectionsOnly(directions, pending)
	}
	request.bindGeneratedDirections(directions)
	if durable {
		generated := request.generatedCandidateRecords(directions, pending)
		if err := e.Store.RecordGeneratedIdeaCandidates(ctx, generated); err != nil {
			return nil, nil, false, err
		}
	}
	return append(recovered, directions...), nil, false, nil
}

func (e *Engine) loadReservedDirectionCandidates(ctx context.Context, candidateIDs map[string]string) ([]model.Direction, map[string]string, error) {
	var recovered []model.Direction
	pending := map[string]string{}
	for category, id := range candidateIDs {
		candidate, generated, err := e.Store.GeneratedIdeaCandidate(ctx, id)
		if err != nil {
			return nil, nil, err
		}
		if generated {
			recovered = append(recovered, candidate)
		} else {
			pending[category] = id
		}
	}
	return recovered, pending, nil
}

func (request directionGenerationRequest) generationPrompt(durable bool, pending map[string]string, rejected error) string {
	input := request.prompt
	input += "\nUse the pinned repository sources and complete project history to check whether behavior is already implemented, including implementations that are not registered or named the same way as a proposal. Do not suggest functionality already delivered by current source; retain the exact source evidence when rejecting an implemented duplicate."
	if durable {
		var allowed []string
		for _, category := range directionCategories {
			if pending[category] != "" {
				allowed = append(allowed, category)
			}
		}
		input += "\nOnly these directions have a reserved candidate allowance: " + strings.Join(allowed, ", ") + ". Do not generate any other direction."
	}
	if rejected != nil {
		input += "\nRepair only these missing or duplicate categories: " + strings.Join(missingDirectionCategories(request.accepted), ", ") + ". Keep all previously accepted proposals unchanged. Prior batch finding: " + rejected.Error()
	}
	if len(request.accepted) > 0 {
		input += "\nAlready accepted proposals to preserve verbatim: " + jsonText(request.accepted) + "\nGenerate candidates only for the missing categories: " + strings.Join(missingDirectionCategories(request.accepted), ", ")
	}
	return input
}

func reservedDirectionsOnly(directions []model.Direction, pending map[string]string) []model.Direction {
	eligible := directions[:0]
	for _, direction := range directions {
		if pending[direction.Category] != "" {
			eligible = append(eligible, direction)
		}
	}
	return eligible
}

func (request directionGenerationRequest) bindGeneratedDirections(directions []model.Direction) {
	for n := range directions {
		directions[n].ProjectID = request.project.ID
		id := request.candidateIDs[directions[n].Category]
		if id == "" {
			id = model.NewIdeaID()
		}
		directions[n].ID = id
	}
}

func (request directionGenerationRequest) generatedCandidateRecords(directions []model.Direction, pending map[string]string) map[string]model.Direction {
	generated := map[string]model.Direction{}
	for _, direction := range directions {
		id := request.candidateIDs[direction.Category]
		if _, exists := generated[id]; id != "" && !exists {
			generated[id] = direction
		}
	}
	for category, id := range pending {
		if _, exists := generated[id]; !exists {
			generated[id] = model.Direction{ID: id, ProjectID: request.project.ID, Category: category}
		}
	}
	return generated
}
