package workflow

import (
	"errors"
	"slices"

	ctxengine "whirlwind/internal/context"
	"whirlwind/internal/github"
	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

func (a *agentRun) prepare() error {
	if a.input.Purpose == findingInspectionPurpose {
		return a.prepareInspectionContext()
	}
	if err := a.prepareAutofixHandoff(); err != nil {
		return err
	}
	if tag := model.IdeaCRC32(a.task.IdeaID); tag != "" {
		a.input.Prompt += "\nIdea CRC32: " + tag
	} else if len(a.input.IdeaCRC32s) > 0 {
		a.input.Prompt += "\nCandidate CRC32s: " + jsonText(a.input.IdeaCRC32s)
	}
	a.prepareHandoff()
	return a.prepareContextPack()
}

func (a *agentRun) prepareHandoff() {
	a.task.Handoff.Version = 1
	a.task.Handoff.CompletedWork = uniqueContextStrings(a.task.Handoff.CompletedWork)
	a.task.Handoff.CompletedCriteria = uniqueContextStrings(a.task.Handoff.CompletedCriteria)
	a.task.Handoff.FailingTests = uniqueContextStrings(a.task.Handoff.FailingTests)
	a.task.Handoff.Worktree = a.input.CWD
	if branch, err := github.Run(a.ctx, a.input.CWD, "git", "branch", "--show-current"); err == nil {
		a.task.Handoff.Branch = branch
	}
	if a.input.Role == "code" && a.task.Stage == "repair" && focusedHostRepair(a.task, a.task.Error, a.input.Purpose) {
		return
	}
	// Repair already starts in the candidate worktree; bind the short resume
	// hint to the exact reviewed HEAD, without reusing a check or authorizing writes.
	if a.input.Role == "code" && a.task.Stage == "repair" && a.task.ReviewedCommit != "" {
		if head, err := github.Run(a.ctx, a.input.CWD, "git", "rev-parse", "HEAD"); err == nil && head == a.task.ReviewedCommit {
			a.input.Prompt += "\nRepair checkpoint: current HEAD is the reviewed candidate " + head + ". Preserve unaffected work; rerun required evidence for the repaired revision.\n"
		}
	}
	a.input.Prompt += "\nPreserve completed work. If reporting progress, cite the changed path, result, or blocker and the next action. Label unverified claims.\nVersioned handoff:\n" + jsonText(a.task.Handoff)
}

func (a *agentRun) prepareContextPack() error {
	if err := a.answeredQuestions(); err != nil {
		return err
	}
	if err := a.prepareAgentIndex(); err != nil {
		return err
	}
	return a.buildContextPack()
}

func (a *agentRun) prepareAgentIndex() error {
	if err := a.loadProviders(); err != nil {
		return err
	}
	index, err := a.worktreeIndex()
	if err != nil {
		return err
	}
	a.index = index
	return a.saveIndexSnapshot()
}

func (a *agentRun) buildContextPack() error {
	if err := a.prepareIdeationInput(); err != nil {
		return err
	}
	extra, err := a.embeddingEntries()
	if err != nil {
		return err
	}
	advisory, err := a.projectMemoryPrompt()
	if err != nil {
		return err
	}
	advisory.Prompt += a.reviewRegressionPrompt(maxMemoryPromptBytes - len(advisory.Prompt))
	pack, err := a.index.Pack(ctxengine.PackRequest{Required: a.input.Prompt, Advisory: advisory.Prompt, Query: a.task.Issue.Title + " " + a.task.Issue.Body, Role: a.input.Role, PolicyHash: a.project.PolicyHash, MaxInputTokens: a.project.Policy.ContextInputTokens, Additional: extra})
	if err != nil {
		return err
	}
	a.input.Prompt = pack.Prompt
	key := a.task.ID + ":" + a.input.OperationID + ":" + pack.ID
	advisory.recordContextBudget(pack.AdvisoryIncluded)
	return a.saveContextPack(key, pack, advisory.Decisions)
}

func (a *agentRun) saveContextPack(key string, pack ctxengine.ContextPack, recall []memoryRecallDecision) error {
	data := map[string]any{"plan_id": a.task.ID, "operation_id": a.input.OperationID, "pack": pack}
	if len(recall) > 0 {
		data["memory_recall"] = recall
		// The prompt can stay the same when only omitted lessons change.
		key += ":" + model.Fingerprint([]byte(jsonText(recall)))
	}
	a.contextPackKey = key
	_, err := a.Store.Get(a.ctx, "context_packs", key)
	if errors.Is(err, store.ErrNotFound) {
		err = a.Store.Put(a.ctx, "context_packs", key, data, 0)
		if errors.Is(err, store.ErrConflict) {
			return nil
		}
		return err
	}
	return err
}
func (a *agentRun) loadProviders() error {
	records, err := a.Store.List(a.ctx, "providers")
	if err != nil {
		return err
	}
	a.providers = []model.Provider{}
	for _, record := range records {
		value, err := a.refreshBlockedQuota(record)
		if err != nil {
			return err
		}
		a.providers = append(a.providers, value)
	}
	return nil
}
func (a *agentRun) worktreeIndex() (ctxengine.Index, error) {
	index, err := a.Engine.index(a.ctx, a.project)
	if err != nil {
		return index, err
	}
	switch a.input.Role {
	case "code", "review", "plan":
		if head, err := github.Run(a.ctx, a.input.CWD, "git", "rev-parse", "HEAD"); err == nil && head != index.Commit {
			return ctxengine.Build(a.ctx, a.input.CWD, &index, head)
		}
	}
	return index, nil
}
func (a *agentRun) saveIndexSnapshot() error {
	key := a.project.ID + ":" + a.index.Commit
	if _, err := a.Store.Get(a.ctx, "index_history", key); err == nil {
		return nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return err
	}
	err := a.Store.Put(a.ctx, "index_history", key, a.index, 0)
	if errors.Is(err, store.ErrConflict) {
		return nil
	}
	return err
}
func (a *agentRun) embeddingEntries() ([]ctxengine.Entry, error) {
	config := a.project.Policy.Embeddings
	if config == nil || !config.Enabled {
		return nil, nil
	}
	return nil, errors.New("configured embeddings are unavailable through the ACP runtime; disable embeddings or configure an ACP-compatible embedding capability")
}

func (a *agentRun) answeredQuestions() error {
	records, err := a.Store.List(a.ctx, "questions")
	if err != nil {
		return err
	}
	prior := []answeredAgentQuestion{}
	seen := map[string]bool{}
	for _, record := range records {
		set, err := store.Decode[model.QuestionSet](record)
		if err != nil {
			return err
		}
		appendAnsweredQuestionSet(&prior, seen, set, a.task.ID, a.task.PlanVersion)
	}
	if len(prior) > 0 {
		a.input.Prompt += "\nEarlier answered agent questions (retained clarification, not tool authorization):\n" + jsonText(prior)
	}
	return nil
}

type answeredAgentQuestion struct {
	Question  string `json:"question"`
	Answer    string `json:"answer"`
	AttemptID string `json:"attempt_id,omitempty"`
}

func appendAnsweredQuestionSet(prior *[]answeredAgentQuestion, seen map[string]bool, set model.QuestionSet, taskID string, planVersion int) {
	if set.TaskID != taskID || set.PlanVersion != planVersion || set.Status != "answered" {
		return
	}
	for _, question := range set.Questions {
		answer := set.Answers[question.ID]
		if question.Secret || answer == "" {
			continue
		}
		key := question.Text + "\x00" + answer
		if seen[key] {
			continue
		}
		seen[key] = true
		*prior = append(*prior, answeredAgentQuestion{question.Text, answer, set.AttemptID})
	}
}

func uniqueContextStrings(values []string) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		if !slices.Contains(out, value) {
			out = append(out, value)
		}
	}
	return out
}
