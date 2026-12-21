package execution

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"

	"whirlwind/internal/model"
)

func ForProvider(cwd string, readOnly bool, hash string, policy *model.SandboxPolicy, command []string) (Profile, error) {
	p, err := ForPolicy(cwd, readOnly, hash, policy)
	return addProviderRuntime(p, command, err)
}

// ForDetachedReadOnlyProvider prepares a standalone evidence directory without Git metadata grants.
func ForDetachedReadOnlyProvider(cwd, hash string, policy *model.SandboxPolicy, command []string) (Profile, error) {
	p, err := forPolicy(cwd, true, hash, policy, false)
	return addProviderRuntime(p, command, err)
}

func addProviderRuntime(p Profile, command []string, err error) (Profile, error) {
	if err != nil {
		return p, err
	}
	b, _ := json.Marshal(command)
	sum := sha256.Sum256(b)
	p.CommandHash = hex.EncodeToString(sum[:])
	// Missing programs still get a profile identity; the launch boundary refuses them.
	if openShellLauncher(p.Launcher) || len(command) == 0 {
		return p, nil
	}
	executable, err := exec.LookPath(command[0])
	if err != nil {
		return p, nil
	}
	roots, err := providerReadRoots(command, executable)
	if err != nil {
		return p, err
	}
	p.ReadRoots = append(p.ReadRoots, roots...)
	slices.Sort(p.ReadRoots)
	return ForCommand(p, command)
}

func forPolicy(cwd string, readOnly bool, hash string, policy *model.SandboxPolicy, includeGitMetadata bool) (Profile, error) {
	root, err := boundedWorktreeRoot(cwd)
	if err != nil {
		return Profile{}, err
	}
	p := Profile{Version: "nono-0.81.0-v2", CWD: root, ReadOnly: readOnly, PolicyHash: hash, ReadRoots: []string{}, Domains: []string{}, Environment: []string{}}
	if err := applyPolicy(&p, policy); err != nil {
		return Profile{}, err
	}
	for _, values := range [][]string{p.ReadRoots, p.Domains, p.Environment} {
		slices.Sort(values)
	}
	p.Launcher = defaultLauncher()
	// Linked worktrees keep object/index metadata outside their source directory.
	// Grant those Git metadata directories read-only, never their parent repository.
	if includeGitMetadata {
		p.ReadRoots = append(p.ReadRoots, gitMetadataReadRoots(root)...)
		slices.Sort(p.ReadRoots)
	}
	if err := validateCredentialGrants(p); err != nil {
		return Profile{}, err
	}
	return p, nil
}

func providerReadRoots(command []string, executable string) ([]string, error) {
	paths := []string{executable}
	for _, arg := range command[1:] {
		if !filepath.IsAbs(arg) {
			continue
		}
		if info, err := os.Stat(arg); err == nil && info.Mode().IsRegular() {
			paths = append(paths, arg)
		}
	}
	var roots []string
	for _, path := range paths {
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			return nil, err
		}
		roots = append(roots, resolved)
		if packageRoot, ok := providerPackageRoot(resolved); ok {
			roots = append(roots, packageRoot)
		}
	}
	return roots, nil
}

func providerPackageRoot(path string) (string, bool) {
	if root, ok := cursorRuntimeRoot(path); ok {
		return root, true
	}
	switch filepath.Ext(path) {
	case ".js", ".mjs", ".cjs":
		dir := filepath.Dir(path)
		for depth := 0; depth < 4; depth++ {
			if _, err := os.Stat(filepath.Join(dir, "package.json")); err == nil {
				return nodeModuleRoot(dir), true
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
			dir = parent
		}
	}
	return "", false
}

// Cursor's versioned shell launcher loads sibling Node chunks and native modules.
// Bound the grant to that selected installation, never versions or the host home.
func cursorRuntimeRoot(path string) (string, bool) {
	dir := filepath.Dir(path)
	versions := filepath.Dir(dir)
	if filepath.Base(path) != "cursor-agent" || filepath.Base(versions) != "versions" || filepath.Base(filepath.Dir(versions)) != "cursor-agent" {
		return "", false
	}
	for _, name := range []string{"package.json", "index.js", "node"} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil || !info.Mode().IsRegular() {
			return "", false
		}
	}
	return dir, true
}

// Node resolves transitive dependencies through the containing installation's
// node_modules tree. Grant installed code, never the installation's parent.
func nodeModuleRoot(packageRoot string) string {
	for directory := packageRoot; directory != filepath.Dir(directory); directory = filepath.Dir(directory) {
		if filepath.Base(directory) == "node_modules" {
			return directory
		}
	}
	return packageRoot
}
