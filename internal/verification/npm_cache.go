package verification

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"whirlwind/internal/model"
	"whirlwind/internal/process"
)

func NeedsNpm(commands []JobCommand) bool {
	return slices.ContainsFunc(commands, func(c JobCommand) bool { return len(c.Command) > 0 && isNpmJobCommand(c) })
}

type npmInputs struct{ pkg, lock []byte }

func npmOutput(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
	cmd := process.Command(ctx, name, args...)
	cmd.Dir = dir
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := process.Run(cmd); err != nil {
		return nil, fmt.Errorf("%s %s: %w", name, args[0], err)
	}
	return out.Bytes(), nil
}

func committedInputs(ctx context.Context, repo, commit string) (npmInputs, error) {
	var inputs npmInputs
	if !model.ValidGitObjectID(commit) {
		return inputs, errors.New("full commit SHA required")
	}
	for name, target := range map[string]*[]byte{"package.json": &inputs.pkg, "package-lock.json": &inputs.lock} {
		data, err := npmOutput(ctx, repo, "git", "cat-file", "blob", commit+"^{commit}:"+name)
		if err != nil {
			return inputs, fmt.Errorf("read committed %s: %w", name, err)
		}
		if len(data) > 16<<20 || !json.Valid(data) {
			return inputs, fmt.Errorf("invalid committed %s", name)
		}
		*target = data
	}
	return inputs, nil
}

func (i npmInputs) path(ctx context.Context, root string) (string, error) {
	node, err := npmOutput(ctx, "", "node", "--version")
	if err != nil {
		return "", err
	}
	key := fmt.Sprintf("%x:%x:%s:%s:%s", sha256.Sum256(i.pkg), sha256.Sum256(i.lock), strings.TrimSpace(string(node)), runtime.GOOS, runtime.GOARCH)
	return filepath.Join(root, fmt.Sprintf("npm-%x", sha256.Sum256([]byte(key)))), nil
}
func (i npmInputs) match(root string) (*NpmDependencies, error) {
	dep, err := FreezeNpmDependencies(root)
	if err != nil {
		return nil, err
	}
	if dep.PackageSHA256 != fmt.Sprintf("%x", sha256.Sum256(i.pkg)) || dep.LockSHA256 != fmt.Sprintf("%x", sha256.Sum256(i.lock)) {
		return nil, errors.New("npm bundle differs from pinned package files")
	}
	if err := i.checkInstalled(dep.Root); err != nil {
		return nil, err
	}
	return dep, nil
}

// npm lockfiles v2 and v3 list exact install paths. Optional native packages
// may legitimately be absent on a different platform.
func (i npmInputs) checkInstalled(root string) error {
	var lock struct {
		Packages map[string]struct {
			Version                     string
			Optional, DevOptional, Link bool
		}
	}
	if err := json.Unmarshal(i.lock, &lock); err != nil {
		return err
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer dir.Close()
	for path, want := range lock.Packages {
		if !strings.HasPrefix(path, "node_modules/") || want.Link || want.Version == "" {
			continue
		}
		file := filepath.Join(path, "package.json")
		raw, err := dir.ReadFile(file)
		if os.IsNotExist(err) && (want.Optional || want.DevOptional) {
			continue
		}
		if err != nil {
			return fmt.Errorf("npm bundle missing %s: %w", file, err)
		}
		var got struct{ Version string }
		if json.Unmarshal(raw, &got) != nil || got.Version != want.Version {
			return fmt.Errorf("npm bundle %s does not match locked version %s", file, want.Version)
		}
	}
	return nil
}
func (i npmInputs) resolve(ctx context.Context, root string) (*NpmDependencies, error) {
	if legacy, err := i.match(root); err == nil {
		return legacy, nil
	}
	path, err := i.path(ctx, root)
	if err != nil {
		return nil, err
	}
	return i.match(path)
}
func ResolveNpm(ctx context.Context, root, repo, commit string) (*NpmDependencies, error) {
	inputs, err := committedInputs(ctx, repo, commit)
	if err != nil {
		return nil, err
	}
	return inputs.resolve(ctx, root)
}
func ResolvePreviewNpm(ctx context.Context, root, stage string) (string, error) {
	if _, err := npmPackageInputs(stage); err != nil {
		return "", err
	}
	pkg, err := os.ReadFile(filepath.Join(stage, "package.json"))
	if err != nil {
		return "", err
	}
	lock, err := os.ReadFile(filepath.Join(stage, "package-lock.json"))
	if err != nil {
		return "", err
	}
	dep, err := (npmInputs{pkg, lock}).resolve(ctx, root)
	if err != nil {
		return "", err
	}
	return dep.Root, nil
}

// PrepareNpm is operator-only. Workers only look up immutable cache entries.
func PrepareNpm(ctx context.Context, root, repo, commit string) (string, error) {
	inputs, err := committedInputs(ctx, repo, commit)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(root) || qualityPathsOverlap(root, repo) {
		return "", errors.New("configure an absolute npm cache outside the checkout")
	}
	if err = os.MkdirAll(root, 0700); err != nil {
		return "", err
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	repo, err = filepath.EvalSymlinks(repo)
	if err != nil {
		return "", err
	}
	if qualityPathsOverlap(root, repo) {
		return "", errors.New("npm cache overlaps checkout")
	}
	dest, err := inputs.path(ctx, root)
	if err != nil {
		return "", err
	}
	if _, err = inputs.match(dest); err == nil {
		return dest, nil
	}
	temp, err := os.MkdirTemp(root, ".prepare-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(temp)
	for file, data := range map[string][]byte{"package.json": inputs.pkg, "package-lock.json": inputs.lock} {
		if err = os.WriteFile(filepath.Join(temp, file), data, 0600); err != nil {
			return "", err
		}
	}
	cmd := process.Command(ctx, "npm", "ci", "--ignore-scripts", "--no-audit", "--no-fund", "--include=dev")
	cmd.Dir = temp
	cmd.Stderr = os.Stderr
	if err = process.Run(cmd); err != nil {
		return "", fmt.Errorf("npm ci: %w", err)
	}
	if err = os.MkdirAll(filepath.Join(temp, "node_modules"), 0700); err != nil {
		return "", err
	}
	if _, err = inputs.match(temp); err != nil {
		return "", err
	}
	if err = ctx.Err(); err != nil {
		return "", err
	}
	if err = os.Rename(temp, dest); err != nil {
		if _, check := inputs.match(dest); check != nil {
			return "", fmt.Errorf("publish npm bundle: %w", err)
		}
	}
	return dest, nil
}
