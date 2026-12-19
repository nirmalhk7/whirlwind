package workflow

import (
	"context"
	"errors"
	"strings"
	"testing"

	"whirlwind/internal/model"
	"whirlwind/internal/provider"
	"whirlwind/internal/store"
)

const humanReconsiderationDay = "2026-11-07"
const distinctHumanReconsiderationReason = "The team validated current evidence and wants a distinct remediation"

type reconsiderationPromptCapture struct {
	fixture           *ideationFixture
	generationPrompts []string
}

func (a *reconsiderationPromptCapture) Run(ctx context.Context, input provider.Input, hooks provider.Hooks) (provider.Output, error) {
	if strings.Contains(input.Prompt, "Candidate ideas:") {
		return a.fixture.Run(ctx, input, hooks)
	}
	a.generationPrompts = append(a.generationPrompts, input.Prompt)
	return a.fixture.Run(ctx, input, hooks)
}

func TestHumanReconsiderationCannotBypassLocalSimilarityOnce(t *testing.T) {
	prepared := prepareNoveltyTest(t, []string{`{"unique":true}`})
	old, request, humanReason := prepareHumanReconsiderationRequest(t, prepared, "The current team explicitly wants this reconsidered despite unchanged evidence")

	prepared.fixture.batch[0].PredecessorID = old.ID
	prepared.fixture.batch[0].RevisitReason = humanReason
	prepared.fixture.batch[0].Status = "rejected"
	prepared.fixture.batch[0].Selected = true
	capture := &reconsiderationPromptCapture{fixture: prepared.fixture}
	prepared.engine.Adapter = func(model.Provider) provider.Adapter { return capture }

	err := prepared.engine.Ideate(context.Background(), prepared.project, humanReconsiderationDay)
	if !errors.Is(err, errIncompleteIdeation) {
		t.Fatalf("same-evidence human reconsideration should be blocked by the local similarity gate, got %v", err)
	}
	assertHumanReconsiderationPrompt(t, capture.generationPrompts, request, humanReason)
	assertBlockedHumanReconsiderationOutcome(t, prepared, old, request)
}

func prepareHumanReconsiderationRequest(t *testing.T, prepared noveltyTestFixture, humanReason string) (model.Direction, model.ProposalReconsideration, string) {
	t.Helper()
	ctx := context.Background()
	old := prepared.fixture.batch[0]
	old.ID = "rejected-for-reconsideration"
	old.ProjectID = prepared.project.ID
	old.Status = "rejected"
	old.RejectionReason = "The earlier change lacked current evidence"
	requireWorkflowSuccess(t, prepared.engine.Store.Put(ctx, "directions", old.ID, old, 0))
	oldRecord, err := prepared.engine.Store.Get(ctx, "directions", old.ID)
	requireWorkflowSuccess(t, err)
	prompt, _, snapshot, _, err := prepared.engine.prepareDiscovery(ctx, prepared.project)
	requireWorkflowSuccess(t, err)
	if prompt == "" {
		t.Fatal("expected initial repository discovery prompt")
	}
	requireWorkflowSuccess(t, prepared.engine.saveDiscoverySnapshot(ctx, prepared.project.ID, snapshot))
	request := model.ProposalReconsideration{
		ID: "human-reconsideration-request", ProjectID: prepared.project.ID, PredecessorID: old.ID,
		Reason: humanReason, Status: "pending", RequestedDirectionVersion: oldRecord.Version + 1,
	}
	requireWorkflowSuccess(t, prepared.engine.Store.Put(ctx, "proposal_reconsiderations", request.ID, request, 0))
	old.Status = "reconsider_requested"
	old.Selected = false
	requireWorkflowSuccess(t, prepared.engine.Store.Put(ctx, "directions", old.ID, old, oldRecord.Version))
	if _, err := prepared.engine.Store.PendingProposalReconsideration(ctx, prepared.project.ID, old.ID, humanReason); err != nil {
		t.Fatalf("host request was not active before ideation: %v", err)
	}
	return old, request, humanReason
}

func TestDistinctHumanReconsiderationCanBeSelected(t *testing.T) {
	prepared := prepareNoveltyTest(t, []string{`{"unique":true}`})
	old, request, reason := prepareHumanReconsiderationRequest(t, prepared, distinctHumanReconsiderationReason)
	candidate := &prepared.fixture.batch[0]
	candidate.Title = "Retry throttled requests with jitter"
	candidate.Problem = "Transient provider throttling can delay otherwise recoverable work."
	candidate.Description = "Spread retries to reduce repeated throttling."
	candidate.Mechanism = "Apply bounded randomized delay before retrying a throttled request."
	candidate.Components = []string{"internal/retry"}
	candidate.PredecessorID = old.ID
	candidate.RevisitReason = reason

	if err := prepared.engine.Ideate(context.Background(), prepared.project, humanReconsiderationDay); err != nil {
		t.Fatalf("distinct evidence-backed reconsideration did not complete: %v", err)
	}
	published := findDirectionByDayAndCategory(t, prepared.engine.Store, context.Background(), prepared.project.ID, humanReconsiderationDay, "expand")
	if published.PredecessorID != old.ID || published.RevisitReason != reason {
		t.Fatalf("distinct linked proposal lost its revisit metadata: %+v", published)
	}
	assertHumanRevisitSelectionUpdatesOwner(t, prepared, published, request)
}

func assertHumanRevisitSelectionUpdatesOwner(t *testing.T, prepared noveltyTestFixture, published model.Direction, request model.ProposalReconsideration) {
	t.Helper()
	ctx := context.Background()
	publishedRecord, err := prepared.engine.Store.Get(ctx, "ideas", published.ID)
	requireWorkflowSuccess(t, err)
	idea, err := store.Decode[model.Idea](publishedRecord)
	requireWorkflowSuccess(t, err)
	if idea.DecisionStatus != "draft" || idea.NoveltyOutcome != "distinct" {
		t.Fatalf("distinct linked proposal should await approval: %+v", idea)
	}
	idea.DecisionStatus = "approved"
	requireWorkflowSuccess(t, prepared.engine.Store.Put(ctx, "ideas", published.ID, idea, publishedRecord.Version))
	proposal, err := prepared.engine.Store.ProposalByID(ctx, prepared.project.ID, published.ID)
	requireWorkflowSuccess(t, err)
	if proposal.Status != "approved" || proposal.PredecessorID != request.PredecessorID {
		t.Fatalf("approved distinct revisit did not preserve its link: %+v", proposal)
	}
	requestRecord, err := prepared.engine.Store.Get(ctx, "proposal_reconsiderations", request.ID)
	requireWorkflowSuccess(t, err)
	consumed, err := store.Decode[model.ProposalReconsideration](requestRecord)
	if err != nil || consumed.Status != "consumed" || consumed.CandidateID != published.ID {
		t.Fatalf("selection changed consumed human authorization: %+v err=%v", consumed, err)
	}
}

func assertHumanReconsiderationPrompt(t *testing.T, prompts []string, request model.ProposalReconsideration, reason string) {
	t.Helper()
	for _, prompt := range prompts {
		if strings.Contains(prompt, reason) && strings.Contains(prompt, request.ID) {
			return
		}
	}
	t.Fatalf("generator did not receive bounded trusted human request context in any call (%d calls)", len(prompts))
}

func assertBlockedHumanReconsiderationOutcome(t *testing.T, prepared noveltyTestFixture, old model.Direction, request model.ProposalReconsideration) {
	t.Helper()
	ctx := context.Background()
	rows, err := prepared.engine.Store.List(ctx, "directions")
	requireWorkflowSuccess(t, err)
	linkedCount, categories := countHumanReconsiderationDirections(t, rows, prepared.project.ID, old.ID)
	if linkedCount != 0 {
		t.Fatalf("human reconsideration bypassed local similarity and published a linked repeat: count=%d", linkedCount)
	}
	if len(categories) != 3 {
		t.Fatalf("similarity rejection discarded distinct category proposals: categories=%v", categories)
	}
	requestRecord, err := prepared.engine.Store.Get(ctx, "proposal_reconsiderations", request.ID)
	requireWorkflowSuccess(t, err)
	consumed, err := store.Decode[model.ProposalReconsideration](requestRecord)
	if err != nil || consumed.Status != "consumed" || consumed.CandidateID == "" {
		t.Fatalf("evaluated human reconsideration was not consumed exactly once: %+v err=%v", consumed, err)
	}
}

func countHumanReconsiderationDirections(t *testing.T, rows []model.Record, projectID, predecessorID string) (int, map[string]bool) {
	t.Helper()
	linkedCount := 0
	categories := map[string]bool{}
	for _, row := range rows {
		direction, err := store.Decode[model.Direction](row)
		requireWorkflowSuccess(t, err)
		if direction.PredecessorID == predecessorID && direction.Day == humanReconsiderationDay {
			linkedCount++
		}
		if direction.ProjectID == projectID && direction.Day == humanReconsiderationDay {
			categories[direction.Category] = true
		}
	}
	return linkedCount, categories
}
