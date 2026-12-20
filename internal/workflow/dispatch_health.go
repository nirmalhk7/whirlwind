package workflow

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

func (e *Engine) DispatchHealth() model.DispatchHealth {
	var health model.DispatchHealth
	if state := e.dispatchHealth.Load(); state != nil {
		health = *state
	}
	if reason := e.settingsBlock.Load(); reason != nil {
		health.Checked, health.BlockReason = true, *reason
	}
	return health
}

func (e *Engine) dispatchSettings(ctx context.Context) (Settings, error) {
	if err := e.Store.RefreshSettings(ctx); err != nil {
		if ctx.Err() == nil {
			reason := dispatchRecoveryReason(err)
			e.settingsBlock.Store(&reason)
		}
		return Settings{}, err
	}
	e.settingsBlock.Store(nil)
	return e.settings(store.WithoutSettingsSource(ctx)), nil
}

func (e *Engine) checkDispatchRecovery(ctx context.Context) error {
	g := &e.guard
	g.Lock()
	defer g.Unlock()
	if err := e.checkDisk(ctx); err != nil {
		return err
	}
	if time.Now().Before(g.next) {
		return errors.Join(errDispatchBlocked, g.recovery)
	}
	err := e.reconcileStandaloneRuntimes(ctx)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	g.recovery = err
	e.publishHealth(err)
	if err == nil {
		g.retries = 0
		return nil
	}
	if isDiskFull(err) {
		e.holdDisk()
	}
	if errors.Is(err, errRuntimeCleanup) {
		delay := time.Minute
		if g.retries < 5 {
			delay = time.Second << g.retries
			g.retries++
		}
		g.next = time.Now().Add(delay)
		time.AfterFunc(delay, e.Wake)
	}
	return errors.Join(errDispatchBlocked, err)
}
func dispatchRecoveryReason(err error) string {
	if err == nil {
		return ""
	}
	text := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, store.RedactText(err.Error()))
	text = strings.Join(strings.Fields(text), " ")
	if text == "" {
		return "Sandbox recovery could not be verified"
	}
	const maxRunes = 800
	if clean := []rune(text); len(clean) > maxRunes {
		return string(clean[:maxRunes]) + "…"
	}
	return text
}
