package github

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"whirlwind/internal/model"
	"whirlwind/internal/process"
)

// CheckoutRoot requires the supplied path itself to be a Git working tree root.
func CheckoutRoot(ctx context.Context, path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", errors.New("absolute local Git working tree path required")
	}
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	cmd := process.Command(ctx, "git", "rev-parse", "--show-toplevel")
	cmd.Dir = canonical
	// Repository discovery must describe this directory, even if Whirlwind
	// was launched from a Git hook with repository-local overrides.
	cmd.Env = slices.DeleteFunc(cmd.Environ(), gitCheckoutOverride)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := process.Run(cmd); err != nil {
		return "", fmt.Errorf("%s is not a Git working tree: %w", path, err)
	}
	top, err := filepath.EvalSymlinks(strings.TrimSuffix(stdout.String(), "\n"))
	if err != nil || top != canonical {
		return "", fmt.Errorf("%s must be the root of a Git working tree", path)
	}
	return canonical, nil
}

func gitCheckoutOverride(entry string) bool {
	for _, name := range []string{"GIT_DIR=", "GIT_WORK_TREE=", "GIT_COMMON_DIR=", "GIT_IMPLICIT_WORK_TREE=", "GIT_CEILING_DIRECTORIES=", "GIT_CONFIG_PARAMETERS=", "GIT_CONFIG_COUNT="} {
		if strings.HasPrefix(entry, name) {
			return true
		}
	}
	return false
}

// ProjectCheckoutStatus rechecks the registered checkout and its configured
// bindings. Persisted onboarding errors remain visible until onboarding succeeds.
func ProjectCheckoutStatus(ctx context.Context, project model.Project, bindings []model.ProjectStatus) model.ProjectStatus {
	status := model.ProjectStatus{ProjectID: project.ID, Path: project.Path, Status: "ERR"}
	root, err := CheckoutRoot(ctx, project.Path)
	if err != nil {
		status.Detail = err.Error()
		return status
	}
	status.CanonicalPath = root
	for _, binding := range bindings {
		if binding.ProjectID != project.ID {
			continue
		}
		if binding.Status != "OK" {
			return binding
		}
		boundRoot := root
		if binding.Path != project.Path {
			boundRoot, err = CheckoutRoot(ctx, binding.Path)
		}
		if err != nil || boundRoot != root {
			status.Path = binding.Path
			status.Detail = "Configured path no longer resolves to the registered Git working tree"
			return status
		}
		status.Path = binding.Path
	}
	status.Status = "OK"
	return status
}
