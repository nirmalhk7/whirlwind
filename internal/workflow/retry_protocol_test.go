package workflow

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"
	"time"

	"whirlwind/internal/model"
	"whirlwind/internal/provider"
	"whirlwind/internal/store"
)

func runFallbackProtocolFixture(ctx context.Context, cwd, outcome string, observe func(string, any)) error {
	command := []string{"/bin/sh", "-c", `
IFS= read -r request || exit 90
printf '%s\n' '{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1}}'
IFS= read -r request || exit 91
printf '%s\n' 'WebSocket 403 Forbidden; switching to HTTPS' >&2
case "$1" in
    exit) exit 137 ;;
    reply) printf '%s\n' '{"jsonrpc":"2.0","id":2,"result":{"stopReason":"end_turn"}}' ;;
    forbidden) printf '%s\n' '{"jsonrpc":"2.0","id":2,"error":{"code":403,"message":"Forbidden"}}' ;;
esac
IFS= read -r ignored
`, "acp-fallback-fixture", outcome}
	rpc, err := provider.Start(ctx, command, cwd, nil, observe)
	if err != nil {
		return err
	}
	if err := rpc.Call(ctx, "initialize", nil, nil); err != nil {
		return errors.Join(err, rpc.Close())
	}
	err = rpc.Call(ctx, "session/prompt", nil, nil)
	return errors.Join(err, rpc.Close())
}

func TestACPForbiddenRPCResponseIsAuthenticationFailure(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := runFallbackProtocolFixture(ctx, t.TempDir(), "forbidden", nil)
	var reply *provider.RPCError
	if !errors.As(err, &reply) || reply.Code != 403 || provider.ClassifyFailure(err) != provider.FailureAuth {
		t.Fatalf("structured 403 lost its authentication classification: %v", err)
	}
}

func TestSilentACPAttemptReportsDeadlineWhenQueueExhausted(t *testing.T) {
	h := newRetryHarness(t, model.AgentChoice{Provider: "fake", Model: "first"})
	h.project.Policy.RunTimeoutSeconds = 0
	h.engine.attemptTimeout = 3 * time.Second
	calls, sawWarning := 0, false
	h.engine.Adapter = func(model.Provider) provider.Adapter {
		return connectionAdapterFunc(func(ctx context.Context, input provider.Input, hooks provider.Hooks) (provider.Output, error) {
			calls++
			return provider.Output{}, runFallbackProtocolFixture(ctx, input.CWD, "stall", func(kind string, data any) {
				if kind == "whirlwind/stderr" && strings.Contains(data.(map[string]any)["text"].(string), "WebSocket 403 Forbidden") {
					sawWarning = true
				}
				hooks.Event(kind, data)
			})
		})
	}
	_, err := h.run(context.Background())
	if calls != 1 || !sawWarning || !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "fake/first: provider attempt reached its wall-clock deadline") || !strings.Contains(err.Error(), "inspect provider activity and process diagnostics") {
		t.Fatalf("silent provider did not give an actionable deadline after one launch: calls=%d warning=%t error=%v", calls, sawWarning, err)
	}
	assertAttemptDeadlineEpisode(t, h)
}

func assertAttemptDeadlineEpisode(t *testing.T, h retryHarness) {
	t.Helper()
	attempt, err := persistedRetryAttempt(h, "first")
	requireWorkflowSuccess(t, err)
	if attempt.Status != "failed" || !attempt.Finished || attempt.RestartCount != 0 || !strings.Contains(attempt.Error, "wall-clock deadline") {
		t.Fatalf("deadline was not persisted as a finished attempt: %+v", attempt)
	}
	record, err := h.engine.Store.Get(context.Background(), "recovery_episodes", attempt.RecoveryEpisodeID)
	requireWorkflowSuccess(t, err)
	episode, err := store.Decode[model.RecoveryEpisode](record)
	requireWorkflowSuccess(t, err)
	if episode.Status != "failed" || episode.FailureKind != "attempt_deadline" || episode.NextRetryAt != "" || nextRestartCount(episode) != 0 {
		t.Fatalf("deadline was persisted as a retryable crash: %+v", episode)
	}
}

func TestACPExitAfterFallbackWarningUsesTransportRecovery(t *testing.T) {
	h := newRetryHarness(t, model.AgentChoice{Provider: "fake", Model: "first"})
	calls := 0
	h.engine.Adapter = func(model.Provider) provider.Adapter {
		return connectionAdapterFunc(func(ctx context.Context, input provider.Input, hooks provider.Hooks) (provider.Output, error) {
			calls++
			if calls == 1 {
				err := runFallbackProtocolFixture(ctx, input.CWD, "exit", hooks.Event)
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ExitCode() != 137 || provider.ClassifyFailure(err) != provider.FailureTransient {
					t.Errorf("exit status lost its transport classification: %v", err)
				}
				return provider.Output{}, err
			}
			err := runFallbackProtocolFixture(ctx, input.CWD, "reply", hooks.Event)
			return provider.Output{Text: "recovered"}, err
		})
	}
	out, err := h.run(context.Background())
	if err != nil || out.Text != "recovered" || calls != 2 {
		t.Fatalf("provider exit did not recover on the same choice: calls=%d output=%+v error=%v", calls, out, err)
	}
}
