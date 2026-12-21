package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"whirlwind/internal/execution"
	"whirlwind/internal/model"
	"whirlwind/internal/provider"
	"whirlwind/internal/store"
)

func TestAgentReceivesOnlyItsHooksFromGlobalSettings(t *testing.T) {
	e, task, cwd := testEngine(t)
	t.Setenv("WHIRLWIND_EXECUTION_LAUNCHER", "")
	t.Setenv("WHIRLWIND_PROCESS_REGISTRY", t.TempDir())
	ctx := context.Background()
	project, err := e.Project(ctx, task.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	project.Policy.AllowedPaths = []string{"**"}
	putFixtureAgent(t, e.Store, "code", map[string]any{"role": "code", "chain": []map[string]string{{"provider": "fake", "model": chosenModelID}}})
	config := json.RawMessage(`{"agent_hooks":{
		"code":{"after":[{"name":"coding-hook","command":["/usr/bin/true"]}]},
		"review":{"after":[{"name":"review-hook","command":["/usr/bin/false"]}]}
	}}`)
	settingsPath := filepath.Join(cwd, "custom-settings.yaml")
	if err := os.WriteFile(settingsPath, []byte("original settings"), 0600); err != nil {
		t.Fatal(err)
	}
	e.Store.Source = &agentHookSettingsSource{path: settingsPath, apply: func(ctx context.Context) error {
		return e.Store.Put(store.WithoutSettingsSource(ctx), "workflow_config", "global", config, 0)
	}}
	var agentInput, hostHooks []byte
	e.codingHookRunner = func(_ context.Context, _ execution.Profile, _ model.Policy, hooks model.AgentHookChecks, before bool) error {
		if !before {
			hostHooks, _ = json.Marshal(hooks)
		}
		return nil
	}
	e.Adapter = func(model.Provider) provider.Adapter {
		return connectionAdapterFunc(func(_ context.Context, input provider.Input, _ provider.Hooks) (provider.Output, error) {
			agentInput, _ = json.Marshal(input)
			client := provider.NewClient(input, provider.Hooks{Permission: func(context.Context, provider.Permission) (bool, error) {
				return true, nil
			}})
			request := provider.Message{Method: "fs/write_text_file", Params: json.RawMessage(`{"path":"custom-settings.yaml","content":"bad"}`)}
			_, err := client.Handle(ctx, request)
			if err == nil || !strings.Contains(err.Error(), "supervisor settings denied") {
				t.Errorf("host ACP write did not protect supervisor settings: %v", err)
			}
			return provider.Output{Text: "completed"}, nil
		})
	}
	out, err := e.agent(ctx, project, task, provider.Input{Role: "code", CWD: cwd, Prompt: "work"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(hostHooks), `"name":"coding-hook"`) || strings.Contains(string(hostHooks), `"name":"review-hook"`) ||
		strings.Contains(string(agentInput), `"name":"coding-hook"`) {
		t.Fatal("host did not retain exclusive ownership of the Coder's configured hooks")
	}
	record, err := e.Store.Get(ctx, "sessions", out.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	attempt, err := store.Decode[model.Attempt](record)
	if err != nil {
		t.Fatal(err)
	}
	_, snapshot, err := e.Store.Artifact(ctx, attempt.InputArtifact)
	if err != nil || !strings.Contains(string(snapshot), `"name":"coding-hook"`) {
		t.Fatalf("hook commands missing from recorded attempt input: %v", err)
	}
}

func TestCodingHookStoresOnlyQltyFindingsAndLocations(t *testing.T) {
	e, task, _ := testEngine(t)
	ctx := t.Context()
	attempt := &agentAttempt{agentRun: &agentRun{Engine: e, task: task,
		project: model.Project{ID: task.ProjectID}, input: provider.Input{Role: "code"}}, id: "coding-attempt"}
	sarif := []byte(`{
		"version":"2.1.0",
		"runs":[{
			"tool":{"driver":{"name":"Qlty","version":"1.0.0"}},
			"invocations":[{"executionSuccessful":true}],
			"results":[{
				"ruleId":"sample-rule","level":"warning","message":{"text":"Fix the check"},
				"locations":[{"physicalLocation":{"artifactLocation":{"uri":"src/app.js"},
					"region":{"startLine":12,"startColumn":3,"snippet":{"text":"discard this source snippet"}}}}],
				"properties":{"discardThisProperty":"fixture"}
			}]
		}]
	}`)
	requireWorkflowSuccess(t, attempt.saveCodingQlty(ctx, "post_coding", "quality", sarif))
	rows, err := e.Store.List(ctx, "coding_hook_findings")
	requireWorkflowSuccess(t, err)
	if len(rows) != 1 {
		t.Fatalf("stored %d reports, want one", len(rows))
	}
	var result struct {
		Phase    string `json:"phase"`
		Findings []struct {
			Rule      string `json:"rule"`
			Locations []struct {
				URI    string `json:"uri"`
				Line   int    `json:"start_line"`
				Column int    `json:"start_column"`
			} `json:"locations"`
		} `json:"findings"`
	}
	requireWorkflowSuccess(t, json.Unmarshal(rows[0].Data, &result))
	if result.Phase != "post_coding" || len(result.Findings) != 1 || result.Findings[0].Rule != "sample-rule" ||
		len(result.Findings[0].Locations) != 1 {
		t.Fatalf("missing normalized Qlty finding: %s", rows[0].Data)
	}
	location := result.Findings[0].Locations[0]
	if location.URI != "src/app.js" || location.Line != 12 || location.Column != 3 {
		t.Fatalf("incorrect finding location: %+v", location)
	}
	for _, omitted := range []string{"discard this source snippet", "discardThisProperty", "invocations"} {
		if strings.Contains(string(rows[0].Data), omitted) {
			t.Errorf("stored unnecessary SARIF data %q", omitted)
		}
	}
}

type agentHookSettingsSource struct {
	path  string
	once  sync.Once
	apply func(context.Context) error
	err   error
}

func (s *agentHookSettingsSource) SettingsPath() string { return s.path }

func (s *agentHookSettingsSource) Refresh(ctx context.Context) error {
	s.once.Do(func() { s.err = s.apply(ctx) })
	return s.err
}

func (*agentHookSettingsSource) Persist(_ context.Context, _ []store.Change, commit func() error) error {
	return commit()
}

func TestCancelledCodingHookRetainsCompletedQltyReport(t *testing.T) {
	e, task, _ := testEngine(t)
	attempt := &agentAttempt{agentRun: &agentRun{Engine: e, task: task,
		project: model.Project{ID: task.ProjectID}, input: provider.Input{Role: "code"}}, id: "interrupted"}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	const finding = `{"ruleId":"retained","message":{"text":"Fix the check"},"locations":[{"physicalLocation":{"artifactLocation":{"uri":"app.go"}}}]}`
	report := codingFixtureResult(model.Check{}, finding, 1)
	if err := attempt.saveCodingQlty(ctx, "pre_coding", "quality", []byte(report.Output)); !errors.Is(err, context.Canceled) {
		t.Fatalf("lost hook cancellation: %v", err)
	}
	rows, err := e.Store.List(t.Context(), "coding_hook_findings")
	requireWorkflowSuccess(t, err)
	if len(rows) != 1 || !strings.Contains(string(rows[0].Data), `"rule":"retained"`) {
		t.Fatalf("missing completed report after cancellation: %v", rows)
	}
}
