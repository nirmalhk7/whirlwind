package workflow

import (
	"context"
	"errors"
	"strings"
	"time"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

const ideationPrefix = "ideation:"

var errIdeationSetupPending = errors.New("project setup must be ready before ideation")

func ideationSetupReady(p model.Project) bool {
	if p.Paused {
		return false
	}
	switch p.Status {
	case "approved", "complete":
		return true
	case "":
		return !p.ManagedPolicy
	default:
		return false
	}
}

func (e *Engine) ideationProject(ctx context.Context, id string) (model.Project, int, error) {
	record, err := e.Store.Get(ctx, "projects", id)
	if err != nil {
		return model.Project{}, 0, err
	}
	project, err := store.Decode[model.Project](record)
	if err != nil {
		return model.Project{}, 0, err
	}
	if !ideationSetupReady(project) {
		return model.Project{}, 0, errIdeationSetupPending
	}
	if project.ManagedPolicy {
		project.Policy, err = e.projectPolicy(ctx, project)
	}
	return project, record.Version, err
}

func (e *Engine) Ideate(ctx context.Context, p model.Project, day string) (resultErr error) {
	ctx, release, err := e.projectRunnerContext(ctx, p.ID)
	if err != nil {
		return err
	}
	defer release()
	if _, err := e.dispatchProject(ctx, p.ID); err != nil {
		return err
	}
	key := "generation:" + p.ID
	lease, err := e.Store.Claim(ctx, key, e.owner, time.Minute)
	if err != nil {
		return err
	}
	defer func() { _ = e.Store.Release(context.Background(), key, e.owner, lease.Fence) }()
	ctx = store.WithLeaseFence(ctx, key, lease)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	ctx = withIdeationHistoryBudget(ctx, e.settings(ctx).Ideation)
	// Recheck setup after acquiring the generation lease.
	current, version, err := e.ideationProject(ctx, p.ID)
	if err != nil {
		return err
	}
	p = current
	if err := e.Store.CheckIdeationDraftLimit(ctx, p.ID); err != nil {
		return err
	}
	if err := e.CheckIdeationPrerequisites(ctx, p); err != nil {
		return err
	}
	ctx, finish, err := e.ensureIdeationOperation(ctx, p, day, version)
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, finish(resultErr)) }()
	e.renewLease(ctx, cancel, key, lease.Fence, nil)
	if err := e.pinIdeationRunIdentity(ctx, p); err != nil {
		return err
	}
	ctx, err = e.withDurableIdeationHistoryBudget(ctx, p.ID)
	if err != nil {
		return err
	}
	if err := e.generateAndSaveIdeation(ctx, p, day); err != nil {
		return err
	}
	return e.resolveProjectNotices(ctx, p, "ideation")
}

func (e *Engine) previousDirections(ctx context.Context, project string, terms ...string) ([]model.Direction, error) {
	historyBudget, _ := discoveryHistoryBudgets(e.settings(ctx).Ideation)
	return e.searchPreviousDirections(ctx, model.ProposalQuery{ProjectID: project, Terms: strings.Join(terms, " ")}, historyBudget)
}

func (settings IdeationSchedule) generationAttempts() int {
	if settings.MaxAttemptsPerDirection > 0 {
		return settings.MaxAttemptsPerDirection
	}
	return 5
}

func discoveryHistoryBudgets(settings IdeationSchedule) (int, int) {
	perRequest := settings.HistoryTokenBudget
	if perRequest <= 0 {
		perRequest = 4000
	}
	runBudget := settings.HistoryRunTokenBudget
	if runBudget <= 0 {
		runBudget = 12000
	}
	perCallBudget := runBudget / settings.generationAttempts()
	if perCallBudget <= 0 {
		perCallBudget = 1
	}
	if perRequest > perCallBudget {
		perRequest = perCallBudget
	}
	planBudget := perRequest / 4
	if planBudget == 0 && perRequest > 1 {
		planBudget = 1
	}
	historyBudget := perRequest - planBudget
	return historyBudget, planBudget
}

func (e *Engine) searchPreviousDirections(ctx context.Context, query model.ProposalQuery, perRequest int) ([]model.Direction, error) {
	settings := e.settings(ctx).Ideation
	limit := settings.HistoryRecordLimit
	if limit <= 0 || limit > 12 {
		limit = 12
	}
	query.Limit = limit
	proposals, err := e.Store.SearchProposals(ctx, query)
	if err != nil {
		return nil, err
	}
	previous := make([]model.Direction, 0, len(proposals))
	for _, proposal := range proposals {
		previous = append(previous, proposalHistoryDirection(proposal))
	}
	return boundProposalHistory(previous, perRequest, limit), nil
}

func boundProposalHistory(history []model.Direction, maxBytes, maxRecords int) []model.Direction {
	if maxRecords <= 0 || maxRecords > 12 {
		maxRecords = 12
	}
	if maxBytes < 0 {
		maxBytes = 0
	}
	bounded := make([]model.Direction, 0, min(len(history), maxRecords))
	for _, proposal := range history {
		if len(bounded) >= maxRecords {
			break
		}
		candidate := append(append([]model.Direction{}, bounded...), proposal)
		if len(jsonText(compactProposalHistory(candidate))) > maxBytes {
			continue
		}
		bounded = append(bounded, proposal)
	}
	return bounded
}
