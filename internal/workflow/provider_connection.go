package workflow

import (
	"context"
	"errors"
	"strings"
	"time"

	"whirlwind/internal/model"
	"whirlwind/internal/process"
	"whirlwind/internal/provider"
	"whirlwind/internal/store"
)

// TestProviderConnection sends one harmless prompt using the configured provider and normal capacity limits.
func (e *Engine) TestProviderConnection(ctx context.Context, p model.Provider, models ...string) (provider.Output, error) {
	selectedModel := ""
	if len(models) > 0 {
		selectedModel = models[0]
	}
	return e.TestProviderChoice(ctx, p, model.AgentChoice{Model: selectedModel})
}

func (e *Engine) TestProviderChoice(ctx context.Context, p model.Provider, choice model.AgentChoice) (provider.Output, error) {
	ctx, release := e.runnerContext(ctx)
	defer release()
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	capacity := model.Project{ID: "provider-test:" + p.ID}
	if err := e.acquire(ctx, capacity); err != nil {
		return provider.Output{}, err
	}
	defer e.release(capacity.ID)
	temporary, err := process.NewTemporary("whirlwind-connectivity-")
	if err != nil {
		return provider.Output{}, err
	}
	workspace := temporary.Path
	defer temporary.Remove()
	marker := "WW_" + store.ID()
	input := provider.Input{Model: choice.Model, Thinking: choice.Thinking, Role: "plan", Purpose: "provider_test", CWD: workspace, ReadOnly: true, Prompt: "Reply with exactly " + marker + ". Do not use tools or inspect or modify files."}
	var out provider.Output
	id := operationID(ctx)
	if id == "" {
		id = store.ID()
	}
	input.OperationID = id
	run := &agentRun{Engine: e, ctx: ctx, project: model.Project{}, task: model.ExecutionPlan{ID: "operation:" + id}, input: input}
	attempt, attemptErr := run.newAttempt(p)
	if attemptErr != nil {
		return out, attemptErr
	}
	out, err = attempt.execute()

	if err != nil {
		return out, err
	}
	switch strings.TrimSpace(out.Text) {
	case "":
		return out, errors.New("provider completed without a reply; check agent setup and retry")
	case marker:
		return out, nil
	default:
		return out, errors.New("provider responded, but did not return the verification code; prompt test failed")
	}
}
