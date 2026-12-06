package verification

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// NpmDependencies selects operator-installed modules for the exact package inputs.
type NpmDependencies struct {
	Root          string `json:"root"`
	PackageSHA256 string `json:"package_sha256"`
	LockSHA256    string `json:"lock_sha256"`
}

func (d NpmDependencies) valid() bool {
	return filepath.IsAbs(d.Root) && filepath.Clean(d.Root) == d.Root && isSHA256(d.PackageSHA256) && isSHA256(d.LockSHA256)
}

func isSHA256(digest string) bool {
	return len(digest) == 64 && gitObject.MatchString(digest)
}

func isNpmJobCommand(command JobCommand) bool {
	name := filepath.Base(command.Command[0])
	return name == "npm" || name == "npm-cli.js"
}

func FreezeNpmDependencies(path string) (*NpmDependencies, error) {
	root, err := filepath.EvalSymlinks(path)
	if err != nil || !filepath.IsAbs(root) {
		return nil, errors.New("configured npm dependencies require an existing absolute bundle directory")
	}
	metadata, err := npmPackageInputs(root)
	if err != nil {
		return nil, err
	}
	info, err := os.Lstat(filepath.Join(root, "node_modules"))
	if err != nil || !info.IsDir() {
		return nil, errors.New("configured npm dependency bundle requires a real node_modules directory")
	}
	return &metadata, nil
}

func npmPackageInputs(root string) (NpmDependencies, error) {
	metadata := NpmDependencies{Root: root}
	for path, digest := range map[string]*string{"package.json": &metadata.PackageSHA256, "package-lock.json": &metadata.LockSHA256} {
		absolute := filepath.Join(root, path)
		info, err := os.Lstat(absolute)
		if err != nil || !info.Mode().IsRegular() {
			return metadata, fmt.Errorf("npm dependency input %s must be a regular file", path)
		}
		*digest, _, err = hashRegularFile(absolute, 16<<20)
		if err != nil {
			return metadata, fmt.Errorf("hash npm dependency input %s: %w", path, err)
		}
	}
	return metadata, nil
}

func (r *jobRunner) stageNpmDependencies(ctx context.Context, stage string) error {
	seed := r.manifest.NpmDependencies
	current, err := FreezeNpmDependencies(seed.Root)
	if err != nil || *current != *seed {
		return errors.New("configured npm dependency bundle changed after the job was prepared")
	}
	repository, err := filepath.EvalSymlinks(r.manifest.Repository)
	if err != nil || qualityPathsOverlap(repository, seed.Root) || qualityPathsOverlap(r.root.Name(), seed.Root) {
		return errors.New("npm dependency bundle must stay outside the project and job directories")
	}
	metadata, err := npmPackageInputs(stage)
	if err != nil || metadata.PackageSHA256 != seed.PackageSHA256 || metadata.LockSHA256 != seed.LockSHA256 {
		return errors.New("checkout package.json or package-lock.json differs from the npm dependency bundle")
	}
	tracked, err := r.gitRaw(ctx, stage, "ls-files", "-z", "--", "node_modules")
	if err != nil || tracked != "" {
		return errors.New("npm dependency staging would overlap tracked checkout content")
	}
	target := filepath.Join(stage, "node_modules")
	if info, err := os.Lstat(target); err == nil {
		if !info.IsDir() {
			return errors.New("staged node_modules must be a real directory")
		}
		return nil
	} else if !os.IsNotExist(err) {
		return err
	}
	// Next.js and other tools require dependencies to resolve inside the checkout.
	// Publish a complete local copy without mounting the operator's bundle.
	temporary, err := os.MkdirTemp(r.root.Name(), "npm-staging-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(temporary) }()
	copied := filepath.Join(temporary, "node_modules")
	if err := os.CopyFS(copied, os.DirFS(filepath.Join(seed.Root, "node_modules"))); err != nil {
		return fmt.Errorf("copy locked npm dependencies: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return os.Rename(copied, target)
}
