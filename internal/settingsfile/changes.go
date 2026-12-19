package settingsfile

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
	"whirlwind/internal/workflow"
)

type configurationChanges struct {
	source               *Source
	ctx                  context.Context
	values               []store.Change
	checkoutIDs          map[string]string
	registeredByCheckout map[string][]checkoutRegistration
	projectCodingSkills  map[string]map[string]string
}

func (s *Source) configurationChanges(ctx context.Context, doc Document) ([]store.Change, error) {
	c := &configurationChanges{source: s, ctx: ctx, values: []store.Change{}}
	queues := doc.agentQueues()
	if err := c.providerValues(doc.Providers, queues); err != nil {
		return nil, err
	}
	policies := doc.approvedPolicies()
	if err := c.projectValues(doc, policies); err != nil {
		return nil, err
	}
	if err := c.settingsValues(doc); err != nil {
		return nil, err
	}
	if err := c.projectPolicyValues(policies); err != nil {
		return nil, err
	}
	if err := c.removals(doc.Providers, queues); err != nil {
		return nil, err
	}
	return c.values, nil
}

func (c *configurationChanges) settingsValues(doc Document) error {
	workers := doc.Workers
	workers.ProjectCodingSkills = c.projectCodingSkills
	if err := c.workerSettings(workers); err != nil {
		return err
	}
	state := model.WorkflowConfig{ActiveMode: model.EffectiveMode(c.source.activeMode), ConfiguredMode: model.EffectiveMode(doc.Mode), RestartRequired: model.EffectiveMode(c.source.activeMode) != model.EffectiveMode(doc.Mode), Integrations: doc.Integrations, AgentHooks: doc.AgentHooks}
	if err := c.appendValue("workflow_config", "global", state); err != nil {
		return err
	}
	return nil
}

func (c *configurationChanges) workerSettings(workers workflow.Settings) error {
	const kind, id = "settings", "global"
	record, err := c.source.store.Get(c.ctx, kind, id)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	if err == nil && equalValue(record.Data, workers) {
		return nil
	}
	previous := workflow.DefaultSettings()
	if err == nil {
		if err := json.Unmarshal(record.Data, &previous); err != nil {
			return err
		}
	}
	c.values = append(c.values, store.Change{Kind: kind, ID: id, Value: workers, Expected: record.Version})
	if previous.Stopped != workers.Stopped {
		activity, _, err := workflow.RunnerActivityChanges(c.ctx, c.source.store, workers.Stopped)
		if err != nil {
			return err
		}
		c.values = append(c.values, activity...)
	}
	return nil
}

func (c *configurationChanges) providerValues(providers []Provider, queues map[string]model.AgentConfig) error {
	for _, p := range providers {
		if err := c.provider(p.withProfileDefaults()); err != nil {
			return err
		}
	}
	for role, queue := range queues {
		if err := c.appendValue("agents", role, queue); err != nil {
			return err
		}
	}
	return nil
}

func (c *configurationChanges) appendValue(kind, id string, value any) error {
	record, err := c.source.store.Get(c.ctx, kind, id)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	if err == nil && equalValue(record.Data, value) {
		return nil
	}
	c.values = append(c.values, store.Change{Kind: kind, ID: id, Value: value, Expected: record.Version})
	return nil
}

func equalValue(data []byte, value any) bool {
	var existing, wanted any
	_ = json.Unmarshal(data, &existing)
	b, _ := json.Marshal(value)
	_ = json.Unmarshal(b, &wanted)
	return reflect.DeepEqual(existing, wanted)
}

func (c *configurationChanges) provider(p Provider) error {
	record, err := c.source.store.Get(c.ctx, "providers", p.ID)
	old := model.Provider{}
	if err == nil {
		old, err = store.Decode[model.Provider](record)
		if err != nil {
			return err
		}
		if reflect.DeepEqual(project(old), p) {
			return nil
		}
	}
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	value := managed(p, old)
	if old.ID != "" && (!reflect.DeepEqual(old.Command, p.Command) || old.QuotaPool != p.QuotaPool) {
		value.Quota = "unknown"
		value.ResetAt = ""
		value.QuotaSnapshot = nil
	}
	return c.appendValue("providers", p.ID, value)
}

func (c *configurationChanges) removals(providers []Provider, queues map[string]model.AgentConfig) error {
	desired := map[string]bool{}
	for _, p := range providers {
		desired[p.withProfileDefaults().ID] = true
	}
	for _, kind := range []string{"providers", "agents"} {
		records, err := c.source.store.List(c.ctx, kind)
		if err != nil {
			return err
		}
		for _, record := range records {
			keep := desired[record.ID]
			if kind == "agents" {
				_, keep = queues[record.ID]
			}
			if !keep {
				c.values = append(c.values, store.Change{Kind: kind, ID: record.ID, Value: store.ConfigurationRemoval{}, Expected: record.Version})
			}
		}
	}
	return nil
}
