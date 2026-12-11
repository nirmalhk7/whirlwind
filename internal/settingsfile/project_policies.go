package settingsfile

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"

	"whirlwind/internal/model"
	"whirlwind/internal/policy"
	"whirlwind/internal/store"
	"whirlwind/internal/workflow"
)

type projectPolicySetting struct {
	ApprovedSHA256 string `json:"approved_sha256"`
	Content        string `json:"content"`
}

func (entry projectPolicySetting) rules(id string) (model.Policy, error) {
	rules, hash, err := policy.ParseManagedPolicy(id, entry.Content)
	if err != nil {
		return rules, fmt.Errorf("project_policies[%q]: %w", id, err)
	}
	if hash != entry.ApprovedSHA256 {
		return rules, fmt.Errorf("project_policies[%q]: approval hash does not match content; use whirlwind policy preview and approve to change the policy", id)
	}
	return rules, nil
}

func (doc Document) validateProjectPolicies() error {
	seen := make(map[string]bool, len(doc.Projects))
	for _, project := range doc.Projects {
		if project.Policy == nil && !project.hasFlatPolicy() {
			continue
		}
		if _, legacy := doc.ProjectPolicies[project.ID]; legacy || seen[project.ID] {
			return fmt.Errorf("projects[%q]: duplicate approval for project %q", project.Path, project.ID)
		}
		seen[project.ID] = true
	}
	for id, entry := range doc.approvedPolicies() {
		if _, err := entry.rules(id); err != nil {
			return err
		}
	}
	return nil
}

func (doc Document) approvedPolicies() map[string]projectPolicySetting {
	entries := make(map[string]projectPolicySetting, len(doc.ProjectPolicies))
	maps.Copy(entries, doc.ProjectPolicies)
	for _, project := range doc.Projects {
		if project.Policy != nil {
			entries[project.ID] = *project.Policy
		}
	}
	return entries
}

func (doc *Document) storeApprovedPolicy(id string, data []byte, bindings map[string]model.ProjectStatus) error {
	var document model.ProjectPolicyDocument
	if err := json.Unmarshal(data, &document); err != nil {
		return err
	}
	if document.ProjectID != id || document.ApprovedSHA256 == "" {
		return errors.New("settings require a project policy document with its approval hash")
	}
	entry := projectPolicySetting{ApprovedSHA256: document.ApprovedSHA256, Content: document.Content}
	for i, project := range doc.Projects {
		if project.ID == id || (project.hasFlatPolicy() && bindings[project.Path].ProjectID == id) {
			doc.Projects[i] = projectSetting{Path: project.Path, ID: id, Policy: &entry, BaseBranch: project.BaseBranch}
			return nil
		}
	}
	if doc.ProjectPolicies == nil {
		doc.ProjectPolicies = make(map[string]projectPolicySetting)
	}
	doc.ProjectPolicies[id] = entry
	return nil
}

func (c *configurationChanges) projectPolicyValues(entries map[string]projectPolicySetting) error {
	for id, entry := range entries {
		if err := c.applyApprovedPolicy(id, entry); err != nil {
			return err
		}
	}
	records, err := c.source.store.List(c.ctx, model.ProjectPolicyResource)
	if err != nil {
		return err
	}
	for _, record := range records {
		if _, exists := entries[record.ID]; exists {
			continue
		}
		document, err := store.Decode[model.ProjectPolicyDocument](record)
		if err != nil {
			return err
		}
		// A migrated approval must have a matching document in the selected file.
		if document.ApprovedSHA256 != "" {
			return fmt.Errorf("project_policies[%q]: missing approved policy; restore the settings entry", record.ID)
		}
	}
	return nil
}

func (c *configurationChanges) applyApprovedPolicy(id string, entry projectPolicySetting) error {
	pending, index := c.pendingProject(id)
	project, exists := pending.Value.(model.Project)
	if !exists {
		record, err := c.source.store.Get(c.ctx, "projects", id)
		if errors.Is(err, store.ErrNotFound) {
			return nil // The settings entry can outlive a temporarily unavailable checkout.
		}
		if err != nil {
			return err
		}
		project, err = store.Decode[model.Project](record)
		if err != nil {
			return err
		}
		pending.Expected = record.Version
	}
	rules, err := entry.rules(id)
	if err != nil {
		return err
	}
	unchanged := project.ManagedPolicy && project.PolicyHash == entry.ApprovedSHA256
	if err := policy.CheckManagedNativeQualityRoot(rules, project.Path); err != nil && !(unchanged && errors.Is(err, os.ErrNotExist)) {
		return err
	}
	if err := c.appendValue(model.ProjectPolicyResource, id, model.ProjectPolicyDocument{
		ProjectID: id, Content: entry.Content, ApprovedSHA256: entry.ApprovedSHA256,
	}); err != nil || unchanged {
		return err
	}
	project.ManagedPolicy = true
	if pending.Expected == 0 {
		// Registration already queued qualification. Put the policy on that project write.
		project.Policy, project.PolicyHash = rules, entry.ApprovedSHA256
		c.values[index].Value = project
		return nil
	}
	changes, err := workflow.ProjectPolicyChanges(c.ctx, c.source.store, project, pending.Expected, rules, entry.ApprovedSHA256)
	if err != nil {
		return err
	}
	if index >= 0 {
		c.values = slices.Delete(c.values, index, index+1)
	}
	c.values = append(c.values, changes...)
	return nil
}

func (c *configurationChanges) pendingProject(id string) (store.Change, int) {
	for i, change := range c.values {
		if change.Kind == "projects" && change.ID == id {
			if _, ok := change.Value.(model.Project); ok {
				return change, i
			}
		}
	}
	return store.Change{}, -1
}
