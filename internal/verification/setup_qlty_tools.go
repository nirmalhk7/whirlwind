package verification

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
)

// QltySetupInstallCommand provisions the scanner packages without scanning source.
func QltySetupInstallCommand() JobCommand {
	return JobCommand{Name: "qlty-install", Command: []string{"qlty", "install", "--no-upgrade-check"}, TimeoutSeconds: 600}
}

func (m JobManifest) isQltySetupInstall(command JobCommand) bool {
	return m.Purpose == ProjectSetupPurpose && !command.ProjectDirectory && command.Mode != "autofix" &&
		command.Name == "qlty-install" && slices.Equal(command.Command, []string{"qlty", "install", "--no-upgrade-check"})
}

// Host Qlty execution is reserved for supervisor-owned checks and setup tools.
func (m JobManifest) runsQltyDirectly(command JobCommand) bool {
	if m.OfflineDockerImage != "" || command.ProjectDirectory {
		return false
	}
	if m.HostQlty && CommandRunsQltyCheck(command) {
		return true
	}
	if m.Purpose != ProjectSetupPurpose {
		return false
	}
	if m.isQltySetupInstall(command) {
		return true
	}
	return slices.Equal(command.Command, []string{"qlty", "--version"}) ||
		slices.Equal(command.Command, []string{"qlty", "config", "show", "--no-upgrade-check"}) ||
		slices.Equal(command.Command, []string{"qlty", "plugins", "list", "--no-upgrade-check"})
}

// CommandRunsQltyCheck identifies a Qlty scan independently of its launch mode.
func CommandRunsQltyCheck(command JobCommand) bool {
	return isQltyCheckCommand(command.Command)
}

// SetupQltyTools pins the operator's preinstalled scanner packages before qualification.
type SetupQltyTools struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

func FreezeSetupQltyTools(path string) (*SetupQltyTools, error) {
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil || !filepath.IsAbs(canonical) || filepath.Base(canonical) != "tools" {
		return nil, errors.New("configured Qlty tools bundle requires an existing absolute tools directory")
	}
	return freezeQltySeed(canonical)
}

// FreezeDefaultQltyTools reuses the installed scanner for Whirlwind's default
// quality configuration. The rest of Qlty's host cache stays outside the job.
func FreezeDefaultQltyTools() (*SetupQltyTools, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	path := filepath.Join(home, ".qlty", "cache", "tools", "gitleaks")
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errors.New("installed Gitleaks cache must be a real directory")
	}
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, err
	}
	return freezeQltySeed(canonical)
}

func freezeQltySeed(canonical string) (*SetupQltyTools, error) {
	digest, err := hashQualityTree(canonical)
	if err != nil {
		return nil, fmt.Errorf("freeze configured Qlty tools bundle: %w", err)
	}
	return &SetupQltyTools{Path: canonical, SHA256: digest}, nil
}

func (r *jobRunner) copySetupQltyTools(ctx context.Context, seed *SetupQltyTools, destination string) error {
	repository, err := filepath.EvalSymlinks(r.manifest.Repository)
	if err != nil {
		return err
	}
	canonical, err := filepath.EvalSymlinks(seed.Path)
	if err != nil || seed.Path != canonical || qualityPathsOverlap(repository, seed.Path) || qualityPathsOverlap(r.root.Name(), seed.Path) {
		return errors.New("configured Qlty tools bundle must remain outside the project and job directories")
	}
	return seed.stage(ctx, destination)
}

func (seed *SetupQltyTools) stage(ctx context.Context, destination string) error {
	if filepath.Base(seed.Path) == "gitleaks" {
		destination = filepath.Join(destination, "gitleaks")
	}
	if _, err := os.Lstat(destination); err == nil {
		digest, err := hashQualityTree(destination)
		if err == nil && digest == seed.SHA256 {
			return nil
		}
		return errors.New("retained setup Qlty tools do not match the frozen bundle")
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := copyApprovedQualityTree(ctx, seed.Path, destination, seed.SHA256); err != nil {
		return fmt.Errorf("stage configured Qlty tools bundle: %w", err)
	}
	return nil
}
