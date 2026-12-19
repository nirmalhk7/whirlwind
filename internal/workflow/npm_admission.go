package workflow

import (
	"context"
	"errors"
	"fmt"
	"time"

	"whirlwind/internal/model"
	"whirlwind/internal/verification"
)

type npmHold struct {
	message string
	retryAt time.Time
}

// Avoid reacquiring leases and starving other projects while the operator prepares dependencies.
func (e *Engine) awaitingBundle(key string) bool {
	e.guard.Lock()
	defer e.guard.Unlock()
	return time.Now().Before(e.guard.npmWarnings[key].retryAt)
}

var errNpmBundle = errors.New("npm dependencies unavailable")

func (e *Engine) requiredBundle(ctx context.Context, key string, p model.Project, root, repo, commit string) (*verification.NpmDependencies, error) {
	dep, err := verification.ResolveNpm(ctx, root, repo, commit)
	e.guard.Lock()
	defer e.guard.Unlock()
	if err != nil {
		err = fmt.Errorf("%s: %w. Run ./bin/whirlwind deps prepare %s --commit %s (%w)", p.ID, errNpmBundle, p.ID, commit, err)
		if e.guard.npmWarnings == nil {
			e.guard.npmWarnings = map[string]npmHold{}
		}
		e.guard.npmWarnings[key] = npmHold{dispatchRecoveryReason(err), time.Now().Add(30 * time.Second)}
		err = errors.Join(ErrProjectSetup, err)
	} else {
		delete(e.guard.npmWarnings, key)
	}
	if e.DispatchHealth().BlockReason == "" {
		e.publishHealth(nil)
	}
	return dep, err
}

func (e *Engine) checkCodingBundle(ctx context.Context, p model.Project, task model.ExecutionPlan) error {
	root := e.settings(ctx).NpmDependencies[p.Path]
	if root == "" || p.Policy.OfflineDockerImage != "" || !verification.NeedsNpm(verificationJobCommands(p.Policy.Checks)) {
		return nil
	}
	_, err := e.requiredBundle(ctx, task.ID, p, root, p.Path, task.Base)
	return err
}
