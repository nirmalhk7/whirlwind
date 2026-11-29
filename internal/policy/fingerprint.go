package policy

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"time"

	"whirlwind/internal/model"
)

type RepositoryFingerprint struct {
	Version     int                    `json:"version"`
	Commit      string                 `json:"commit"`
	Tree        string                 `json:"tree"`
	Fingerprint string                 `json:"fingerprint"`
	Components  []FingerprintComponent `json:"components"`
	Candidates  []CommandCandidate     `json:"candidates"`
	Warnings    []string               `json:"warnings"`
}

type FingerprintComponent struct {
	Directory string     `json:"directory"`
	Language  string     `json:"language"`
	Evidence  []Evidence `json:"evidence"`
}

type Evidence struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

type CommandCandidate struct {
	ID         string     `json:"id"`
	Directory  string     `json:"directory"`
	Kind       string     `json:"kind"`
	Argv       []string   `json:"argv"`
	Confidence string     `json:"confidence"`
	Evidence   []Evidence `json:"evidence"`
	Smoke      bool       `json:"smoke_eligible"`
}

// InspectRepository fingerprints committed, regular Git blobs without checking
// out files, running project commands, or requiring any supervisor state.
func InspectRepository(ctx context.Context, root string) (RepositoryFingerprint, error) {
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	snapshot, err := readRepositorySnapshot(ctx, root)
	if err != nil {
		return RepositoryFingerprint{}, err
	}
	f := RepositoryFingerprint{
		Version: 1, Commit: snapshot.commit, Tree: snapshot.tree,
		Components: []FingerprintComponent{}, Candidates: []CommandCandidate{}, Warnings: []string{},
	}
	layout, err := readFingerprintLayout(ctx, snapshot, &f)
	if err != nil {
		return RepositoryFingerprint{}, err
	}
	layout.detect(&f)
	if len(f.Components) == 0 {
		f.warn(".", "no supported project component found in committed HEAD")
	}
	// The output includes immutable source and ordered evidence, independent of
	// the local checkout path or the time of inspection.
	raw, err := json.Marshal(f)
	if err != nil {
		return RepositoryFingerprint{}, err
	}
	f.Fingerprint = model.Fingerprint(raw)
	return f, nil
}

func (f *RepositoryFingerprint) warn(file, reason string) {
	f.Warnings = append(f.Warnings, file+": "+reason)
}

func (f *RepositoryFingerprint) component(dir, language string, evidence ...Evidence) {
	f.Components = append(f.Components, FingerprintComponent{dir, language, evidence})
}

func (f *RepositoryFingerprint) candidate(dir, kind, confidence string, argv []string, evidence ...Evidence) {
	// The ID names an exact directory, command and kind within the report.
	raw, _ := json.Marshal([]any{dir, kind, argv})
	id := kind + "-" + model.Fingerprint(raw)[:16]
	f.Candidates = append(f.Candidates, CommandCandidate{
		ID: id, Directory: dir, Kind: kind, Argv: argv, Confidence: confidence, Evidence: evidence,
	})
}

type fileSignals struct {
	goSource, goTest         string
	pythonSource, pythonTest string
	tsSource, jsSource       string
}

type componentFiles struct {
	metadata map[string][]byte
	fileSignals
}

type fingerprintLayout map[string]*componentFiles

func readFingerprintLayout(ctx context.Context, s repoSnapshot, f *RepositoryFingerprint) (fingerprintLayout, error) {
	layout := fingerprintLayout{}
	names := slices.Sorted(maps.Keys(s.files))
	const metadataBudget = 16 << 20
	var metadataBytes int64
	for _, name := range names {
		if !fingerprintMetadata(path.Base(name)) {
			continue
		}
		dir := path.Dir(name)
		if layout[dir] == nil {
			layout[dir] = &componentFiles{metadata: map[string][]byte{}}
		}
		meta := layout[dir].metadata
		base := path.Base(name)
		file := s.files[name]
		if !file.regular {
			f.warn(name, "ignored non-regular Git entry")
			continue
		}
		if !readFingerprintContent(base) {
			meta[base] = nil
			continue
		}
		if file.size > fingerprintManifestLimit {
			f.warn(name, "ignored manifest larger than 128 KiB")
			continue
		}
		if file.size+metadataBytes > metadataBudget {
			return nil, fmt.Errorf("committed onboarding manifests exceed the 16 MiB inspection limit")
		}
		metadataBytes += file.size
		data, err := s.git(ctx, int(file.size), "cat-file", "blob", file.object)
		if err != nil {
			return nil, fmt.Errorf("read committed manifest %q: %w", name, err)
		}
		meta[base] = data
	}
	for _, name := range names {
		if s.files[name].regular {
			layout.recordSource(name)
		}
	}
	return layout, nil
}

func fingerprintMetadata(base string) bool {
	return readFingerprintContent(base) || slices.Contains([]string{
		"go.work", "setup.py", "pytest.ini", "tsconfig.json",
		"npm-shrinkwrap.json", "package-lock.json", "pnpm-lock.yaml", "yarn.lock", "bun.lock", "bun.lockb",
	}, base)
}

func readFingerprintContent(base string) bool {
	return base == "go.mod" || base == "pyproject.toml" || base == "package.json" || base == "pnpm-workspace.yaml"
}

func (layout fingerprintLayout) recordSource(name string) {
	ext := path.Ext(name)
	if !slices.Contains([]string{".go", ".py", ".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs"}, ext) {
		return
	}
	for dir := path.Dir(name); ; dir = path.Dir(dir) {
		if files := layout[dir]; files != nil && files.setSource(ext, name) {
			return
		}
		if dir == "." {
			return
		}
	}
}

func (files *componentFiles) has(name string) bool {
	_, exists := files.metadata[name]
	return exists
}

func (files *componentFiles) setSource(ext, name string) bool {
	base := path.Base(name)
	switch {
	case ext == ".go" && files.has("go.mod"):
		if strings.HasPrefix(base, "_") || strings.HasPrefix(base, ".") {
			return true
		}
		if strings.HasSuffix(base, "_test.go") {
			firstPath(&files.goTest, name)
		} else {
			firstPath(&files.goSource, name)
		}
		return true
	case ext == ".py" && (files.has("pyproject.toml") || files.has("setup.py") || files.has("pytest.ini")):
		if strings.HasPrefix(base, "test_") || strings.HasSuffix(base, "_test.py") || (strings.HasPrefix(base, "test") && path.Base(path.Dir(name)) == "tests") {
			firstPath(&files.pythonTest, name)
		} else if base != "setup.py" && base != "conftest.py" {
			firstPath(&files.pythonSource, name)
		}
		return true
	case ext != ".go" && ext != ".py" && files.has("package.json"):
		switch ext {
		case ".ts", ".tsx", ".mts", ".cts":
			if !strings.HasSuffix(base, ".d"+ext) {
				firstPath(&files.tsSource, name)
			}
		default:
			firstPath(&files.jsSource, name)
		}
		return true
	}
	return false
}

func firstPath(existing *string, name string) {
	if *existing == "" {
		*existing = name
	}
}

func (layout fingerprintLayout) detect(f *RepositoryFingerprint) {
	for _, dir := range slices.Sorted(maps.Keys(layout)) {
		files := layout[dir]
		files.detectGo(f, dir)
		files.detectPython(f, dir)
		layout.detectPackage(f, dir)
	}
}
