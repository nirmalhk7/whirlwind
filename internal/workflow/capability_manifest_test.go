package workflow

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"whirlwind/internal/model"
	"whirlwind/internal/provider"
	"whirlwind/internal/store"
)

func TestCapabilityManifestRecordsPreparedAuthorityAndResume(t *testing.T) {
	ctx := context.Background()
	h := newRetryHarness(t)
	readRoot, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const credentialReference = "env://FIXTURE_CREDENTIAL_SOURCE"
	const domain = "service.example.invalid"
	h.project.Policy.Sandbox = &model.SandboxPolicy{
		ReadRoots: []string{readRoot}, AllowedDomains: []string{domain}, Environment: []string{"FIXTURE_SETTING"},
		Credentials: map[string]model.NetworkCredential{
			"fixture": {
				Upstream: "https://" + domain, CredentialKey: credentialReference, EnvVar: "FIXTURE_TOKEN",
				InjectHeader: "Authorization", CredentialFormat: "Bearer {}",
				EndpointRules: []model.NetworkEndpointRule{{Method: "GET", Path: "/fixture"}},
			},
		},
	}
	h.engine.Adapter = func(model.Provider) provider.Adapter {
		return connectionAdapterFunc(func(_ context.Context, _ provider.Input, _ provider.Hooks) (provider.Output, error) {
			return provider.Output{Text: `{"score":9,"findings":[],"summary":"fixture"}`, SessionID: "fixture-session"}, nil
		})
	}
	input := provider.Input{Role: "review", ReadOnly: true, CWD: h.cwd, Prompt: "fixture review"}
	first, err := h.engine.agent(ctx, h.project, h.task, input)
	if err != nil {
		t.Fatal(err)
	}
	manifest, body := readCapabilityManifest(t, h.engine.Store, first.AttemptID)
	if manifest.Version != 1 || manifest.AttemptID != first.AttemptID || manifest.ProjectID != h.project.ID || manifest.PlanID != h.task.ID || manifest.PlanVersion != h.task.PlanVersion || manifest.PolicyHash != h.project.PolicyHash || manifest.ExecutionProfile == "" {
		t.Fatalf("missing attempt provenance: %+v", manifest)
	}
	if !manifest.Filesystem.SourceReadOnly || manifest.Filesystem.Worktree != h.cwd || !slices.Contains(manifest.Filesystem.ReadRoots, readRoot) || !slices.Equal(manifest.CommittedCheckIDs, []string{"test"}) {
		t.Fatalf("wrong filesystem or check authority: %+v", manifest)
	}
	if !slices.Equal(manifest.Network.AllowedDomains, []string{domain}) || manifest.Network.CredentialRouteCount != 1 || !manifest.Runtime.PrivateStateConfigured || manifest.Runtime.EnvironmentExceptionCount != 1 {
		t.Fatalf("wrong runtime or network authority: %+v", manifest)
	}
	for _, secret := range []string{credentialReference, "FIXTURE_TOKEN", "FIXTURE_SETTING", "Authorization", "fixture-session"} {
		if strings.Contains(body, secret) {
			t.Fatalf("manifest contains private data %q", secret)
		}
	}
	second, err := h.engine.agent(ctx, h.project, h.task, input)
	if err != nil {
		t.Fatal(err)
	}
	resumed, _ := readCapabilityManifest(t, h.engine.Store, second.AttemptID)
	if resumed.AttemptID == manifest.AttemptID || resumed.ResumedFromAttemptID != first.AttemptID || resumed.ExecutionProfile != manifest.ExecutionProfile {
		t.Fatalf("resumed authority is not attributable: %+v", resumed)
	}
	if _, original := readCapabilityManifest(t, h.engine.Store, first.AttemptID); original != body {
		t.Fatal("resume rewrote the original attempt manifest")
	}
}

func TestCapabilityManifestReportsScopedBrokerAndExistingSetupDiagnostic(t *testing.T) {
	ctx := context.Background()
	e, project, adapter := integrationDiscoveryFixture(t)
	index, err := e.index(ctx, project)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = e.integrationContext(ctx, project, index.Commit); err != nil {
		t.Fatal(err)
	}
	sessions, err := e.Store.List(ctx, "sessions")
	if err != nil || len(sessions) != 1 {
		t.Fatalf("expected one integration attempt, got %d: %v", len(sessions), err)
	}
	manifest, body := readCapabilityManifest(t, e.Store, sessions[0].ID)
	scopes := manifest.Integrations.SelectedScopes
	if !manifest.Integrations.SelectedReadBroker || manifest.Integrations.NativeAccess || manifest.Integrations.DiscoverConnected || len(scopes) != 1 || scopes[0].Connection.Ref != integrationContextRef || scopes[0].ScopeHash == "" {
		t.Fatalf("wrong selected authority: %+v", manifest.Integrations)
	}
	for _, secret := range []string{adapter.input.MCPBrokerToken, adapter.input.MCPBroker.SocketPath, contextFixtureRepositoryScope} {
		if strings.Contains(body, secret) {
			t.Fatal("manifest contains broker authentication, address or raw scope")
		}
	}
	record, err := e.Store.Get(ctx, "workflow_config", "global")
	if err != nil {
		t.Fatal(err)
	}
	config, err := store.Decode[model.WorkflowConfig](record)
	if err != nil {
		t.Fatal(err)
	}
	config.Integrations.Sources[0].Scopes = []string{"unsupported:fixture"}
	if err = e.Store.Put(ctx, "workflow_config", "global", config, record.Version); err != nil {
		t.Fatal(err)
	}
	if _, _, err = e.integrationContext(ctx, project, index.Commit); err == nil || !strings.Contains(err.Error(), "scope-bound and confirmed read-only") {
		t.Fatalf("missing unsupported-scope setup diagnostic: %v", err)
	}
	sessions, err = e.Store.List(ctx, "sessions")
	if err != nil || len(sessions) != 1 {
		t.Fatalf("unsupported scope reached an agent attempt, got %d sessions: %v", len(sessions), err)
	}
}

func readCapabilityManifest(t *testing.T, database *store.Store, attempt string) (capabilityManifest, string) {
	t.Helper()
	ctx := context.Background()
	events, err := database.AttemptEvents(ctx, attempt, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range events {
		if event.Kind == "capability_manifest" && event.Artifact != nil {
			artifact, body, err := database.Artifact(ctx, event.Artifact.ID)
			if err != nil || artifact.Truncated || artifact.AttemptID != attempt {
				t.Fatalf("unusable manifest artifact: %+v, %v", artifact, err)
			}
			var result capabilityManifest
			if err := json.Unmarshal(body, &result); err != nil {
				t.Fatal(err)
			}
			return result, string(body)
		}
	}
	t.Fatalf("missing capability manifest for attempt %s", attempt)
	return capabilityManifest{}, ""
}
