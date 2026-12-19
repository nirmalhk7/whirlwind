package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"whirlwind/internal/model"
)

func verifyProtocolMessages(t *testing.T, fixture protocolFixture) {
	t.Helper()
	input := Input{CWD: t.TempDir(), Prompt: contractPrompt, ReadOnly: fixture.ReadOnly}
	if fixture.Resume {
		input.SessionID = testSessionID
	}
	var mu sync.Mutex
	var events []string
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := contractAdapter(t, fixture).Run(ctx, input, Hooks{Event: func(kind string, _ any) {
		mu.Lock()
		events = append(events, kind)
		mu.Unlock()
	}})
	if err != nil || out.SessionID != testSessionID || out.Text != contractReply {
		t.Fatalf("message round trip: %+v, %v", out, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(events) < 3 {
		t.Fatalf("missing session/message events: %v", events)
	}
}

func TestACPResumeExcludesReplayedHistory(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := contractAdapter(t, protocolFixture{Kind: "acp", Scenario: "replay", Resume: true}).Run(ctx,
		Input{CWD: t.TempDir(), SessionID: testSessionID, Prompt: contractPrompt}, Hooks{})
	if err != nil || out.Text != contractReply {
		t.Fatalf("current response includes history: %+v, %v", out, err)
	}
}

func TestACPResumeCapabilityAndEmptyLoadResult(t *testing.T) {
	for _, scenario := range []string{contractNoLoad, contractEmptyLoad} {
		t.Run(scenario, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			out, err := contractAdapter(t, protocolFixture{Kind: "acp", Scenario: scenario, Resume: true}).Run(ctx,
				Input{CWD: t.TempDir(), SessionID: testSessionID, Prompt: contractPrompt}, Hooks{})
			if scenario == contractNoLoad {
				if ClassifyFailure(err) != FailureConfiguration || out.Text != "" {
					t.Fatalf("unsupported resume silently replaced session: %+v %v", out, err)
				}
				return
			}
			if err != nil || out.SessionID != testSessionID || out.Text != contractReply {
				t.Fatalf("resume capability/load response mishandled: %+v, %v", out, err)
			}
		})
	}
}

func TestACPNegotiatesResumeWithoutReplay(t *testing.T) {
	for _, scenario := range []string{"resume-preferred", "resume-only", "resume-rejected", "resume-wrong-id", "thinking-resume", "replay", contractEmptyLoad, contractNoLoad} {
		t.Run(scenario, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			var events []string
			var eventsMu sync.Mutex
			in := Input{CWD: t.TempDir(), SessionID: testSessionID, Prompt: contractPrompt}
			s := &providerSession{ctx: ctx, input: in, output: Output{SessionID: in.SessionID}, hooks: Hooks{Event: func(kind string, _ any) {
				eventsMu.Lock()
				defer eventsMu.Unlock()
				events = append(events, kind)
			}}}
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			peer := protocolFixture{Kind: "acp", Scenario: scenario, Resume: true}
			if scenario == "thinking-resume" {
				peer.ReadOnly = true
				peer.Model = contractSelectedModel
				s.input.ReadOnly = true
				s.input.Model = peer.Model
				s.input.Thinking = &model.ThinkingChoice{ConfigID: "effort", Value: "high"}
			}
			fixture, err := json.Marshal(peer)
			if err != nil {
				t.Fatal(err)
			}
			// Exercise the real wire protocol with a synthetic test subprocess only, not a deployed provider.
			rpc, err := Start(ctx, []string{exe, "-test.run=^TestProtocolContractHelper$", "--", string(fixture)}, in.CWD, s.handle)
			if err != nil {
				t.Fatal(err)
			}
			s.rpc = rpc
			err = s.runACP()
			if closeErr := rpc.Close(); closeErr != nil {
				t.Fatal(closeErr)
			}
			out := s.output
			eventsMu.Lock()
			defer eventsMu.Unlock()
			if scenario == contractNoLoad {
				if ClassifyFailure(err) != FailureConfiguration || out.Text != "" {
					t.Fatalf("unsupported resume silently proceeded: %+v %v", out, err)
				}
				return
			}
			if scenario == "resume-rejected" || scenario == "resume-wrong-id" {
				var rpc *RPCError
				correctError := errors.As(err, &rpc) && rpc.Code == -32002
				if scenario == "resume-wrong-id" {
					correctError = err != nil && strings.Contains(err.Error(), "different session ID")
				}
				if !correctError || out.Text != "" || out.SessionID != testSessionID {
					t.Fatalf("resume failure lost or replaced: %+v %v", out, err)
				}
				for _, event := range events {
					if event == "whirlwind/session" || event == "whirlwind/stop" {
						t.Fatalf("unexpected successful session or prompt after rejected resume: %v", events)
					}
				}
				return
			}
			if err != nil || out.SessionID != testSessionID || out.Text != contractReply {
				t.Fatalf("resumed response: %+v %v", out, err)
			}
			if scenario == "thinking-resume" && (out.ResolvedModel != contractSelectedModel || out.EffectiveThinking == nil || out.EffectiveThinking.Value != "high") {
				t.Fatalf("resumed model or thinking not confirmed: %+v", out)
			}
			replayed := false
			for _, event := range events {
				replayed = replayed || event == "whirlwind/replay"
			}
			if replayed != (scenario == "replay" || scenario == contractEmptyLoad) {
				t.Fatalf("incorrect replay behavior: %v", events)
			}
		})
	}
}

func TestProtocolFailures(t *testing.T) {
	cases := []struct{ profile, scenario, want string }{
		{"", contractInitError, contractAuthError},
		{"codex", contractInitError, contractAuthError},
		{"", "incompatible-version", "protocol version"},
		{"", contractEmptySession, "ACP returned empty session ID"},
		{"codex", contractEmptySession, "ACP returned empty session ID"},
		{"", "refusal", "refusal"},
		{"codex", "failed", "fixture turn failed"},
		{"codex", "interrupted", "interrupted"},
		{"", "malformed", "malformed provider frame"},
		{"codex", "malformed", "malformed provider frame"},
		{"", "exit", "exited"},
		{"codex", "exit", "exited"},
	}
	for _, tc := range cases {
		name := tc.profile
		if name == "" {
			name = "acp"
		}
		t.Run(name+"/"+tc.scenario, func(t *testing.T) {
			adapter := contractAdapter(t, protocolFixture{Kind: "acp", ACPProfile: tc.profile, Scenario: tc.scenario})
			cwd := t.TempDir()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_, err := adapter.Run(ctx, Input{CWD: cwd, Prompt: contractPrompt}, Hooks{})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want %q, got %v", tc.want, err)
			}
		})
	}
}

func TestProtocolCancellationDuringPrompt(t *testing.T) {
	for _, profile := range []string{"", "codex"} {
		name := profile
		if name == "" {
			name = "acp"
		}
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_, err := contractAdapter(t, protocolFixture{Kind: "acp", ACPProfile: profile, Scenario: "stall"}).Run(ctx,
				Input{CWD: t.TempDir(), Prompt: contractPrompt}, Hooks{Event: func(kind string, _ any) {
					if kind == "fixture/prompt" {
						cancel()
					}
				}})
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("cancellation lost: %v", err)
			}
		})
	}
}

func TestProtocolCallbacks(t *testing.T) {
	for _, profile := range []string{"", "codex"} {
		name := profile
		if name == "" {
			name = "acp"
		}
		for _, allow := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/allow=%t", name, allow), func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				verifyProtocolCallbacks(t, ctx, profile, allow)
			})
		}
	}
}

func verifyProtocolCallbacks(t *testing.T, ctx context.Context, profile string, allow bool) {
	t.Helper()
	scenario := "deny"
	if allow {
		scenario = "allow"
	}
	out, err := contractAdapter(t, protocolFixture{Kind: "acp", ACPProfile: profile, Scenario: scenario}).Run(ctx,
		Input{CWD: t.TempDir(), Prompt: contractPrompt}, Hooks{
			Permission: func(_ context.Context, p Permission) (bool, error) {
				if !reflect.DeepEqual(p.Command, []string{"go", "test", "./..."}) {
					return false, fmt.Errorf("command lost: %v", p.Command)
				}
				return allow, nil
			},
			Questions: func(_ context.Context, questions []model.Question) (map[string]string, error) {
				if len(questions) != 1 || questions[0].ID != "db" || questions[0].Text != "Which database?" || !reflect.DeepEqual(questions[0].Options, []string{"SQLite", "PostgreSQL"}) {
					return nil, fmt.Errorf("question lost: %+v", questions)
				}
				return map[string]string{"db": "SQLite"}, nil
			},
		})
	if err != nil || out.Text != contractReply {
		t.Fatalf("callback round trip: %+v, %v", out, err)
	}
}
