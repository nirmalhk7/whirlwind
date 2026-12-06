package workflow

import (
	"context"
	"errors"
	"fmt"

	"whirlwind/internal/github"
	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

func (a *agentAttempt) recheckProjectBeforeAdapter(ctx context.Context) error {
	if a.input.Purpose == "provider_test" || a.project.ID == "" {
		return nil
	}
	project, err := a.dispatchProject(ctx, a.project.ID)
	if errors.Is(err, store.ErrNotFound) && a.input.Purpose == "integration:repository_metadata" && a.input.ReadOnly {
		// Registration can read metadata from a valid checkout before its
		// project record exists.
		if _, err := github.CheckoutRoot(ctx, a.project.Path); err != nil {
			return fmt.Errorf("%w: %w", ErrProjectCheckout, err)
		}
		return nil
	}
	if err != nil {
		return err
	}
	if project.Path != a.project.Path {
		return fmt.Errorf("%w: registered project path changed during setup", ErrProjectCheckout)
	}
	return nil
}

var ErrProjectCheckout = errors.New("project Git checkout is unavailable")
var ErrProjectSetup = errors.New("project setup failed; retry project setup before starting workers")

func (e *Engine) checkProjectCheckout(ctx context.Context, project model.Project) error {
	bindings, err := e.Store.Get(ctx, "project_status", "configured")
	var statuses []model.ProjectStatus
	switch {
	case err == nil:
		statuses, err = store.Decode[[]model.ProjectStatus](bindings)
	case errors.Is(err, store.ErrNotFound):
		err = nil
	}
	if err != nil {
		return err
	}
	status := github.ProjectCheckoutStatus(ctx, project, statuses)
	if status.Status != "OK" {
		return fmt.Errorf("%w: %s", ErrProjectCheckout, status.Detail)
	}
	return nil
}
