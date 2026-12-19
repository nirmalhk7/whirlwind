package workflow

import (
	"encoding/json"
	"slices"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

// This is an allowlisted projection of the supervisor's prepared launch profile.
// Provider launchers may add private runtime dependencies and authentication.
// Do not serialize the profile, provider configuration, or broker descriptor here.
type capabilityManifest struct {
	Version              int                    `json:"version"`
	ProjectID            string                 `json:"project_id"`
	PlanID               string                 `json:"plan_id"`
	PlanVersion          int                    `json:"plan_version"`
	AttemptID            string                 `json:"attempt_id"`
	ResumedFromAttemptID string                 `json:"resumed_from_attempt_id,omitempty"`
	PolicyHash           string                 `json:"policy_hash"`
	ExecutionProfile     string                 `json:"execution_profile"`
	Role                 string                 `json:"role"`
	Purpose              string                 `json:"purpose,omitempty"`
	Provider             string                 `json:"provider"`
	Filesystem           capabilityFilesystem   `json:"filesystem"`
	Runtime              capabilityRuntime      `json:"runtime"`
	Network              capabilityNetwork      `json:"network"`
	CommittedCheckIDs    []string               `json:"committed_check_ids,omitempty"`
	BrowserPreview       bool                   `json:"browser_preview,omitempty"`
	Integrations         capabilityIntegrations `json:"integrations"`
}

type capabilityFilesystem struct {
	Worktree       string   `json:"worktree"`
	SourceReadOnly bool     `json:"source_read_only"`
	ReadRoots      []string `json:"read_roots,omitempty"`
	WriteRoots     []string `json:"write_roots,omitempty"`
	AllowedPaths   []string `json:"allowed_paths,omitempty"`
	ProtectedFiles []string `json:"protected_files,omitempty"`
}

type capabilityRuntime struct {
	Kind                      string `json:"kind"`
	ProfileVersion            string `json:"profile_version"`
	PrivateStateConfigured    bool   `json:"private_state_configured"`
	ConfiguredSocketCount     int    `json:"configured_socket_count"`
	EnvironmentExceptionCount int    `json:"environment_exception_count"`
}

type capabilityNetwork struct {
	AllowedDomains       []string `json:"allowed_domains"`
	CredentialRouteCount int      `json:"credential_route_count"`
}

type capabilityIntegrations struct {
	SelectedReadBroker  bool                      `json:"selected_read_broker"`
	NativeAccess        bool                      `json:"native_access"`
	DiscoverConnected   bool                      `json:"discover_connected"`
	RequiredConnections []model.IntegrationTarget `json:"required_connections,omitempty"`
	SelectedScopes      []capabilityScope         `json:"selected_scopes,omitempty"`
}

type capabilityScope struct {
	Connection model.IntegrationTarget `json:"connection"`
	ScopeHash  string                  `json:"scope_hash"`
}

func (a *agentAttempt) saveCapabilityManifest() error {
	state, profile := a.state, a.input.Execution
	if profile == nil {
		return nil
	}
	manifest := capabilityManifest{
		Version: 1, ProjectID: state.ProjectID, PlanID: state.Task, PlanVersion: state.PlanVersion,
		AttemptID: state.AttemptID, ResumedFromAttemptID: state.ResumedFromAttemptID,
		PolicyHash: state.PolicyHash, ExecutionProfile: state.ExecutionProfile,
		Role: state.Role, Purpose: state.Purpose, Provider: state.Provider,
		Filesystem: capabilityFilesystem{
			Worktree: profile.CWD, SourceReadOnly: profile.ReadOnly,
			ReadRoots: sortedCapabilityValues(profile.ReadRoots), WriteRoots: profile.WriteRoots,
			AllowedPaths: profile.AllowedPaths, ProtectedFiles: profile.ProtectedFiles,
		},
		Runtime: capabilityRuntime{
			Kind: state.RuntimeKind, ProfileVersion: profile.Version, PrivateStateConfigured: profile.RuntimeDir != "",
			ConfiguredSocketCount: len(profile.Sockets), EnvironmentExceptionCount: len(profile.Environment),
		},
		Network: capabilityNetwork{
			AllowedDomains: append([]string{}, profile.Domains...), CredentialRouteCount: len(profile.Credentials),
		},
		CommittedCheckIDs: capabilityCheckIDs(a.project.Policy),
		BrowserPreview:    a.browserPreview != nil,
		Integrations:      a.capabilityIntegrations(),
	}
	data, err := json.Marshal(manifest)
	if err != nil {
		return err
	}
	_, err = a.Store.Capture(a.ctx, a.id, "capability_manifest", "application/json", data, store.MessagePayloadLimit, false)
	return err
}

func (a *agentAttempt) capabilityIntegrations() capabilityIntegrations {
	summary := capabilityIntegrations{
		SelectedReadBroker: a.input.Execution.MCPBroker != nil, NativeAccess: a.input.NativeIntegrations,
		DiscoverConnected: a.input.DiscoverConnected, RequiredConnections: a.input.RequiredIntegrations,
	}
	if summary.SelectedReadBroker {
		for _, source := range a.input.SelectedIntegrationScopes {
			summary.SelectedScopes = append(summary.SelectedScopes, capabilityScope{
				Connection: model.IntegrationTarget{Provider: source.Provider, Ref: source.Ref},
				ScopeHash:  digest(sortedCapabilityValues(source.Scopes)),
			})
		}
	}
	return summary
}

func capabilityCheckIDs(rules model.Policy) []string {
	var ids []string
	for _, check := range rules.Checks {
		ids = append(ids, check.Name)
	}
	for _, rule := range rules.RiskRules {
		for _, check := range rule.Checks {
			ids = append(ids, check.Name)
		}
	}
	ids = sortedCapabilityValues(ids)
	return slices.DeleteFunc(ids, func(id string) bool {
		_, err := committedCheck(rules, id)
		return err != nil
	})
}

func sortedCapabilityValues(values []string) []string {
	values = slices.Clone(values)
	slices.Sort(values)
	return slices.Compact(values)
}
