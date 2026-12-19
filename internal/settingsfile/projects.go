package settingsfile

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"syscall"
	"time"

	"whirlwind/internal/model"
	"whirlwind/internal/projectregistry"
	"whirlwind/internal/store"
)

type projectSetting struct {
	VerificationAllowedDomains []string              `json:"verification_allowed_domains,omitempty"`
	Path                       string                `json:"path"`
	ID                         string                `json:"id"`
	BaseBranch                 string                `json:"base_branch,omitempty"`
	Policy                     *projectPolicySetting `json:"policy,omitempty"`
	Checks                     []string              `json:"checks,omitempty"`
	PlaywrightChecks           []model.Check         `json:"playwright_checks,omitempty"`
	PreCoding                  []string              `json:"pre_coding,omitempty"`
	PostCoding                 []string              `json:"post_coding,omitempty"`
	CodingSkills               map[string]string     `json:"coding_skills,omitempty"`
	Allow                      string                `json:"allowed_paths,omitempty"`
	Block                      string                `json:"blocked_paths,omitempty"`
	Root                       string                `json:"qlty_root,omitempty"`
}

func (p *projectSetting) UnmarshalJSON(data []byte) error {
	if data[0] != '{' {
		return json.Unmarshal(data, &p.Path)
	}
	type fields projectSetting
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode((*fields)(p)); err != nil {
		return err
	}
	return p.validateMapping()
}

func (p projectSetting) MarshalJSON() ([]byte, error) {
	if p.Policy == nil && !p.hasFlatPolicy() && p.BaseBranch == "" && len(p.CodingSkills) == 0 {
		return json.Marshal(p.Path)
	}
	type fields projectSetting
	return json.Marshal(fields(p))
}

func (c *configurationChanges) projectValues(doc Document, policies map[string]projectPolicySetting) error {
	previous, err := projectHealthBindings(c.ctx, c.source.store)
	if err != nil {
		return err
	}
	c.checkoutIDs = make(map[string]string, len(doc.Projects))
	c.projectCodingSkills = make(map[string]map[string]string)
	statuses := make([]model.ProjectStatus, 0, len(doc.Projects))
	seen := map[string]model.ProjectStatus{}
	for _, entry := range doc.Projects {
		status, exists := seen[entry.Path]
		if !exists {
			status, err = c.onboardProject(entry, previous[entry.Path])
			if err != nil {
				return err
			}
			seen[entry.Path] = status
			statuses = append(statuses, status)
		}
		if entry.Policy != nil && status.ProjectID != "" && entry.ID != status.ProjectID {
			return fmt.Errorf("projects[%q]: policy approval is for %q, but checkout is registered as %q", entry.Path, entry.ID, status.ProjectID)
		}
		if entry.hasFlatPolicy() && status.ProjectID != "" {
			if _, exists := policies[status.ProjectID]; exists {
				return fmt.Errorf("projects[%q]: duplicate approval for project %q", entry.Path, status.ProjectID)
			}
			approval, err := entry.flatApproval(status.ProjectID)
			if err != nil {
				return err
			}
			policies[status.ProjectID] = approval
		}
		if status.Status == "OK" && status.CanonicalPath != "" && len(entry.CodingSkills) > 0 {
			configured := c.projectCodingSkills[status.CanonicalPath]
			if configured == nil {
				configured = make(map[string]string, len(entry.CodingSkills))
				c.projectCodingSkills[status.CanonicalPath] = configured
			}
			for name, directory := range entry.CodingSkills {
				if previous, exists := configured[name]; exists && previous != directory {
					return fmt.Errorf("projects[%q].coding_skills contains conflicting directories for %q", entry.Path, name)
				}
				configured[name] = directory
			}
		}
	}
	return c.appendValue("project_status", "configured", statuses)
}

func projectHealthBindings(ctx context.Context, s *store.Store) (map[string]model.ProjectStatus, error) {
	bindings := map[string]model.ProjectStatus{}
	record, err := s.Get(ctx, "project_status", "configured")
	if errors.Is(err, store.ErrNotFound) {
		return bindings, nil
	}
	if err != nil {
		return nil, err
	}
	statuses, err := store.Decode[[]model.ProjectStatus](record)
	if err != nil {
		return nil, err
	}
	for _, status := range statuses {
		bindings[status.Path] = status
	}
	return bindings, nil
}

func (c *configurationChanges) onboardProject(entry projectSetting, previous model.ProjectStatus) (model.ProjectStatus, error) {
	path := entry.Path
	status := model.ProjectStatus{Path: path, Status: "ERR"}
	if !filepath.IsAbs(path) {
		status.Detail = "Absolute local Git repository path required"
		return status, nil
	}
	status.ProjectID = previous.ProjectID
	status.CanonicalPath = previous.CanonicalPath
	ctx, cancel := context.WithTimeout(c.ctx, 5*time.Second)
	defer cancel()
	canonical, err := projectregistry.Root(ctx, path)
	if err != nil {
		if errors.Is(err, syscall.ENOSPC) {
			return status, err
		}
		status.Detail = err.Error()
		return status, c.ctx.Err()
	}
	// A resolved alias may now point at a different repository.
	status.ProjectID = ""
	status.CanonicalPath = canonical
	if id := c.checkoutIDs[canonical]; id != "" {
		status.Status, status.ProjectID = "OK", id
		return status, nil
	}
	registrations, err := c.checkoutRegistrations(canonical, previous)
	if err != nil {
		return status, err
	}
	var loaded model.Project
	externalPolicy := entry.Policy != nil || entry.hasFlatPolicy()
	if len(registrations) > 0 && (registrations[0].project.ManagedPolicy || externalPolicy) {
		// A managed policy lives in Whirlwind state, so refresh only Git metadata.
		loaded.Repo, loaded.RemoteURL, err = projectregistry.Origin(ctx, canonical)
	} else if externalPolicy {
		loaded, err = projectregistry.LoadWithExternalPolicy(ctx, filepath.Base(canonical), canonical)
		loaded.ID = entry.ID
	} else {
		loaded, err = projectregistry.Load(ctx, filepath.Base(canonical), canonical)
	}
	if len(registrations) > 0 {
		status.ProjectID = registrations[0].record.ID
	}
	if err != nil {
		if errors.Is(err, syscall.ENOSPC) {
			return status, err
		}
		status.Detail = "Onboarding failed: " + err.Error()
		return status, c.ctx.Err()
	}
	if len(registrations) == 0 {
		loaded.BaseBranch = entry.BaseBranch
		if entry.ID != "" {
			loaded.ID = entry.ID
		}
		c.registerProject(loaded)
		status.ProjectID = loaded.ID
	} else {
		c.preserveCheckoutIdentity(registrations, loaded.Repo, loaded.RemoteURL, entry.BaseBranch)
	}
	c.checkoutIDs[canonical] = status.ProjectID
	status.Status = "OK"
	return status, nil
}

func (c *configurationChanges) registerProject(project model.Project) {
	project.Status = "draft"
	c.values = append(c.values, store.UnregisteredCheckoutPrecondition(project), store.Change{Kind: "projects", ID: project.ID, Value: project})
	c.values = append(c.values, store.InitialProjectWork(project.ID, time.Now())...)
}
