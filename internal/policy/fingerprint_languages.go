package policy

import (
	"encoding/json"
	"path"
	"slices"
	"strings"

	"github.com/pelletier/go-toml/v2"
	"go.yaml.in/yaml/v3"
	"golang.org/x/mod/modfile"
)

const (
	confidenceHigh   = "high"
	confidenceMedium = "medium"
	confidenceLow    = "low"
)

// GoCheckCommand and PackageScriptCommand are also used by the legacy
// policy generator. A candidate alone carries no execution authority.
func GoCheckCommand(kind string) []string {
	if kind == "test" {
		return []string{"go", "test", "-json", "./..."}
	}
	return []string{"go", kind, "./..."}
}

func OnboardingGoTestCommand() []string {
	return []string{"go", "test", "-count=1", "-json", "./..."}
}

func PackageScriptCommand(manager, script string) []string {
	return []string{manager, "run", script}
}

func SupportedPackageManager(name string) bool {
	return slices.Contains([]string{"npm", "pnpm", "yarn", "bun"}, name)
}

func (files *componentFiles) detectGo(f *RepositoryFingerprint, dir string) {
	if files.has("go.work") {
		f.component(dir, "go-workspace", Evidence{path.Join(dir, "go.work"), "Go workspace marker. Commands are proposed per module."})
	}
	if !files.has("go.mod") {
		return
	}
	manifest := path.Join(dir, "go.mod")
	module, err := modfile.Parse(manifest, files.metadata["go.mod"], nil)
	if err != nil || module.Module == nil {
		f.warn(manifest, "invalid Go module manifest")
		return
	}
	declared := Evidence{manifest, "declares a Go module"}
	if files.goSource == "" && files.goTest == "" {
		f.warn(manifest, "no tracked Go source or test files in this module")
		return
	}
	source := files.goSource
	if source == "" {
		source = files.goTest
	}
	f.component(dir, "go", declared, Evidence{source, "tracked Go source"})
	if files.goSource != "" {
		f.candidate(dir, "build", confidenceHigh, GoCheckCommand("build"), declared, Evidence{files.goSource, "tracked non-test Go source by filename"})
	}
	if files.goTest == "" {
		f.candidate(dir, "test", confidenceMedium, GoCheckCommand("test"), declared, Evidence{source, "Go test convention. No tracked _test.go file found."})
		return
	}
	f.candidate(dir, "test", confidenceHigh, OnboardingGoTestCommand(), declared, Evidence{files.goTest, "tracked Go test file by filename"})
	f.Candidates[len(f.Candidates)-1].Smoke = true
}

type pythonManifest struct {
	Project     map[string]any `toml:"project"`
	BuildSystem struct {
		Backend string `toml:"build-backend"`
	} `toml:"build-system"`
	Tool struct {
		Poetry map[string]any `toml:"poetry"`
		Pytest map[string]any `toml:"pytest"`
	} `toml:"tool"`
}

func (files *componentFiles) detectPython(f *RepositoryFingerprint, dir string) {
	var project pythonManifest
	manifest := path.Join(dir, "pyproject.toml")
	if files.has("pyproject.toml") {
		if err := toml.Unmarshal(files.metadata["pyproject.toml"], &project); err != nil {
			f.warn(manifest, "invalid pyproject.toml")
			project = pythonManifest{}
		}
	}
	metadata := pythonEvidence(files, dir, project)
	if metadata.Path == "" || files.pythonSource == "" && files.pythonTest == "" {
		return
	}
	source := files.pythonSource
	if source == "" {
		source = files.pythonTest
	}
	f.component(dir, "python", metadata, Evidence{source, "tracked Python source"})
	if project.BuildSystem.Backend != "" || files.has("setup.py") {
		f.candidate(dir, "build", confidenceHigh, []string{"python", "-m", "build"}, metadata, Evidence{source, "tracked Python source"})
	}
	if files.pythonTest == "" {
		return
	}
	test := Evidence{files.pythonTest, "tracked Python test by filename"}
	switch {
	case files.has("pytest.ini"):
		f.candidate(dir, "test", confidenceHigh, []string{"python", "-m", "pytest"}, Evidence{path.Join(dir, "pytest.ini"), "pytest configuration"}, test)
	case project.Tool.Pytest != nil:
		f.candidate(dir, "test", confidenceHigh, []string{"python", "-m", "pytest"}, Evidence{manifest, "pytest configuration"}, test)
	default:
		f.candidate(dir, "test", confidenceLow, []string{"python", "-m", "pytest"}, metadata, test, Evidence{test.Path, "confirm the test runner and dependencies"})
	}
}

func pythonEvidence(files *componentFiles, dir string, project pythonManifest) Evidence {
	manifest := path.Join(dir, "pyproject.toml")
	switch {
	case project.BuildSystem.Backend != "":
		return Evidence{manifest, "declares a Python build backend"}
	case files.has("setup.py"):
		return Evidence{path.Join(dir, "setup.py"), "legacy Python packaging marker"}
	case project.Project != nil || project.Tool.Poetry != nil:
		return Evidence{manifest, "declares Python project metadata"}
	case files.has("pytest.ini"):
		return Evidence{path.Join(dir, "pytest.ini"), "pytest configuration"}
	case project.Tool.Pytest != nil:
		return Evidence{manifest, "pytest configuration"}
	}
	return Evidence{}
}

type packageManifest struct {
	PackageManager  string            `json:"packageManager"`
	Scripts         map[string]string `json:"scripts"`
	Dependencies    map[string]string `json:"dependencies"`
	DevDependencies map[string]string `json:"devDependencies"`
	Workspaces      json.RawMessage   `json:"workspaces"`
}

type managerSignal struct {
	name string
	Evidence
	inherited bool
}

func (layout fingerprintLayout) detectPackage(f *RepositoryFingerprint, dir string) {
	files := layout[dir]
	if !files.has("package.json") {
		return
	}
	manifest := path.Join(dir, "package.json")
	var pkg packageManifest
	if json.Unmarshal(files.metadata["package.json"], &pkg) != nil || strings.TrimSpace(string(files.metadata["package.json"])) == "null" {
		f.warn(manifest, "invalid package.json")
		return
	}
	language, evidence := files.packageEvidence(dir, pkg)
	if language == "" {
		return
	}
	f.component(dir, language, evidence...)
	managers := layout.packageManagers(f, dir, pkg)
	for _, kind := range []string{"build", "test"} {
		script := strings.TrimSpace(pkg.Scripts[kind])
		if script == "" {
			continue
		}
		if kind == "test" && script == `echo "Error: no test specified" && exit 1` {
			f.warn(manifest, "ignored npm init placeholder test script")
			continue
		}
		for _, manager := range managers {
			confidence := confidenceHigh
			switch {
			case len(managers) > 1:
				confidence = confidenceLow
			case manager.inherited || manager.Reason == defaultManagerReason:
				confidence = confidenceMedium
			}
			f.candidate(dir, kind, confidence, PackageScriptCommand(manager.name, kind),
				Evidence{manifest, "declares scripts." + kind}, manager.Evidence)
		}
	}
}

func (files *componentFiles) packageEvidence(dir string, pkg packageManifest) (string, []Evidence) {
	manifest := path.Join(dir, "package.json")
	declared := Evidence{manifest, "Node package manifest"}
	switch {
	case files.tsSource != "":
		return "typescript", []Evidence{declared, {files.tsSource, "tracked TypeScript source"}}
	case files.has("tsconfig.json"):
		return "typescript", []Evidence{declared, {path.Join(dir, "tsconfig.json"), "TypeScript configuration marker"}}
	case pkg.Dependencies["typescript"] != "" || pkg.DevDependencies["typescript"] != "":
		return "typescript", []Evidence{declared, {manifest, "declares a TypeScript dependency"}}
	case files.jsSource != "":
		return "javascript", []Evidence{declared, {files.jsSource, "tracked JavaScript source"}}
	case strings.TrimSpace(pkg.Scripts["build"]) != "" || strings.TrimSpace(pkg.Scripts["test"]) != "":
		return "node", []Evidence{declared, {manifest, "declares a build or test script"}}
	}
	return "", nil
}

const defaultManagerReason = "no package manager declaration or lockfile. npm is the conventional fallback."

func (layout fingerprintLayout) packageManagers(f *RepositoryFingerprint, dir string, pkg packageManifest) []managerSignal {
	local, supported := managerSignals(dir, pkg, layout[dir])
	if !supported {
		f.warn(path.Join(dir, "package.json"), "unsupported packageManager declaration. Choose the command manually.")
		return nil
	}
	inherited := false
	if len(local) == 0 {
		local, supported = layout.ancestorManagerSignals(dir)
		inherited = len(local) == 1
	}
	switch {
	case !supported:
		f.warn(dir, "unsupported workspace packageManager declaration. Choose the command manually.")
		return nil
	case len(local) > 1:
		f.warn(dir, "conflicting package manager evidence. Review the alternatives.")
	case inherited:
		local[0].inherited = true
	case len(local) == 0:
		local = []managerSignal{{name: "npm", Evidence: Evidence{path.Join(dir, "package.json"), defaultManagerReason}}}
	}
	return local
}

func (layout fingerprintLayout) ancestorManagerSignals(dir string) ([]managerSignal, bool) {
	for ancestor := dir; ancestor != "."; {
		ancestor = path.Dir(ancestor)
		files := layout[ancestor]
		if files == nil {
			continue
		}
		var pkg packageManifest
		_ = json.Unmarshal(files.metadata["package.json"], &pkg)
		var patterns []string
		if data, ok := files.metadata["pnpm-workspace.yaml"]; ok {
			var workspace struct{ Packages []string }
			if yaml.Unmarshal(data, &workspace) == nil {
				patterns = workspace.Packages
			}
		} else {
			patterns = workspacePatterns(pkg.Workspaces)
		}
		if workspaceIncludes(strings.TrimPrefix(dir, ancestor+"/"), patterns) {
			return managerSignals(ancestor, pkg, files)
		}
	}
	return nil, true
}

func workspacePatterns(raw json.RawMessage) []string {
	var patterns []string
	if json.Unmarshal(raw, &patterns) == nil {
		return patterns
	}
	var config struct{ Packages []string }
	_ = json.Unmarshal(raw, &config)
	return config.Packages
}

func workspaceIncludes(dir string, patterns []string) bool {
	included := false
	for _, pattern := range patterns {
		exclude := strings.HasPrefix(pattern, "!")
		pattern = strings.TrimPrefix(strings.TrimPrefix(pattern, "!"), "./")
		if Match(pattern, dir) {
			if exclude {
				return false
			}
			included = true
		}
	}
	return included
}

func managerSignals(dir string, pkg packageManifest, files *componentFiles) ([]managerSignal, bool) {
	var signals []managerSignal
	if pkg.PackageManager != "" {
		name, _, _ := strings.Cut(pkg.PackageManager, "@")
		if !SupportedPackageManager(name) {
			return nil, false
		}
		signals = append(signals, managerSignal{name: name, Evidence: Evidence{path.Join(dir, "package.json"), "packageManager declaration"}})
	}
	for _, lock := range []struct{ file, name string }{
		{"npm-shrinkwrap.json", "npm"}, {"package-lock.json", "npm"},
		{"pnpm-workspace.yaml", "pnpm"}, {"pnpm-lock.yaml", "pnpm"}, {"yarn.lock", "yarn"},
		{"bun.lock", "bun"}, {"bun.lockb", "bun"},
	} {
		if files.has(lock.file) && !slices.ContainsFunc(signals, func(s managerSignal) bool { return s.name == lock.name }) {
			signals = append(signals, managerSignal{name: lock.name, Evidence: Evidence{path.Join(dir, lock.file), "package manager lockfile or workspace marker"}})
		}
	}
	return signals, true
}
