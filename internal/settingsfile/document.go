package settingsfile

import (
	"encoding/json"

	"whirlwind/internal/model"
	"whirlwind/internal/provider"
	"whirlwind/internal/store"
)

func (doc *Document) apply(change store.Change, bindings map[string]model.ProjectStatus) error {
	data, err := json.Marshal(change.Value)
	if err != nil {
		return err
	}
	switch change.Kind {
	case "settings":
		err = json.Unmarshal(data, &doc.Workers)
	case "agents":
		var value model.AgentConfig
		if err = json.Unmarshal(data, &value); err == nil {
			doc.Agents[change.ID] = value.Chain
		}
	case "providers":
		var value model.Provider
		if err = json.Unmarshal(data, &value); err == nil {
			doc.setProvider(project(value))
		}
	case model.ProjectPolicyResource:
		err = doc.storeApprovedPolicy(change.ID, data, bindings)
	}
	return err
}

func (doc *Document) setProvider(p Provider) {
	for i, old := range doc.Providers {
		if old.withProfileDefaults().ID == p.ID {
			doc.Providers[i] = p
			return
		}
	}
	doc.Providers = append(doc.Providers, p)
}

const sharedAgentQueue = "default"

func (doc Document) agentQueues() map[string]model.AgentConfig {
	queues := make(map[string]model.AgentConfig, len(doc.Agents))
	if chain, ok := doc.Agents[sharedAgentQueue]; ok {
		for _, role := range model.AgentRoles() {
			queues[role] = model.AgentConfig{Role: role, Chain: chain, InheritedFrom: sharedAgentQueue}
		}
	}
	for role, chain := range doc.Agents {
		if role != sharedAgentQueue {
			queues[role] = model.AgentConfig{Role: role, Chain: chain}
		}
	}
	return queues
}

func (p Provider) withProfileDefaults() Provider {
	if p.Kind != "" || p.ACPProfile == "" {
		return p
	}
	p.Kind = "acp"
	if p.ID == "" {
		p.ID = p.ACPProfile
	}
	for _, builtIn := range provider.Defaults("") {
		if builtIn.ACPProfile != p.ACPProfile {
			continue
		}
		if p.Name == "" {
			p.Name = builtIn.Name
		}
		if p.Capabilities == nil {
			p.Capabilities = builtIn.Capabilities
		}
		break
	}
	return p
}
