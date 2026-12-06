package projectregistry

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"whirlwind/internal/github"
	"whirlwind/internal/model"
	"whirlwind/internal/policy"
	"whirlwind/internal/workflow"
)

func Root(ctx context.Context, path string) (string, error) {
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	topLevel, err := github.Run(ctx, canonical, "git", "rev-parse", "--show-toplevel")
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(topLevel)
}

func Load(ctx context.Context, name, inputPath string) (model.Project, error) {
	return load(ctx, name, inputPath, localProjectPolicy)
}

// LoadWithExternalPolicy reads Git metadata for a checkout whose rules come
// from the operator's settings.
func LoadWithExternalPolicy(ctx context.Context, name, inputPath string) (model.Project, error) {
	return load(ctx, name, inputPath, func(string) (model.Policy, string, error) {
		return model.Policy{}, "", nil
	})
}

func load(ctx context.Context, name, inputPath string, readPolicy func(string) (model.Policy, string, error)) (model.Project, error) {
	if strings.TrimSpace(name) == "" {
		return model.Project{}, errors.New("project name is required")
	}
	path, err := Root(ctx, inputPath)
	if err != nil {
		return model.Project{}, err
	}
	repo, remoteURL, err := Origin(ctx, path)
	if err != nil {
		return model.Project{}, err
	}
	branch := repositoryBranch(ctx, path)
	rules, policyHash, err := readPolicy(path)
	if err != nil {
		return model.Project{}, err
	}
	status := "draft"
	if policyHash != "" {
		status = "approved"
	}
	return model.Project{Status: status, ID: model.ProjectID(path), Name: name, Repo: repo, RemoteURL: remoteURL, DefaultBranch: branch, Path: path, Policy: rules, PolicyHash: policyHash}, nil
}

// Origin reads the repository key and remote for an already resolved checkout.
func Origin(ctx context.Context, path string) (string, string, error) {
	repo, remoteURL := path, ""
	remoteNames, err := github.Run(ctx, path, "git", "remote")
	if err != nil {
		return "", "", err
	}
	if remotes := strings.Fields(remoteNames); len(remotes) > 0 {
		name := remotes[0]
		for _, remote := range remotes {
			if remote == "origin" {
				name = remote
				break
			}
		}
		remote, err := github.Run(ctx, path, "git", "remote", "get-url", name)
		if err != nil {
			return "", "", fmt.Errorf("repository remote %s: %w", name, err)
		}
		remoteURL, err = workflow.CanonicalRemote(remote)
		if err != nil {
			return "", "", fmt.Errorf("repository remote: %w", err)
		}
		repo = remoteURL
	}
	return repo, remoteURL, nil
}

func repositoryBranch(ctx context.Context, path string) string {
	branch, _ := github.Run(ctx, path, "git", "branch", "--show-current")
	branch = strings.TrimSpace(branch)
	if branch == "" {
		branch, _ = github.Run(ctx, path, "git", "symbolic-ref", "--short", "HEAD")
		return strings.TrimSpace(branch)
	}
	return branch
}

func localProjectPolicy(path string) (model.Policy, string, error) {
	rules := model.Policy{}
	policyHash := ""
	policyYML := filepath.Join(path, ".whirlwind.yml")
	policyYAML := filepath.Join(path, ".whirlwind.yaml")
	if _, err := os.Lstat(policyYAML); err == nil {
		policyYML = policyYAML
	} else if !errors.Is(err, os.ErrNotExist) {
		return rules, policyHash, err
	}
	if _, err := os.Lstat(policyYML); err == nil {
		rules, policyHash, err = policy.LoadForOnboarding(path)
		if err != nil {
			return rules, policyHash, fmt.Errorf("project policy: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return rules, policyHash, err
	}
	return rules, policyHash, nil
}
