package workflow

import (
	"context"
	"sort"
	"strings"

	ctxengine "whirlwind/internal/context"
	"whirlwind/internal/model"
	"whirlwind/internal/policy"
)

const ideationRepositoryContextLimit = 24000

type ideationRepositoryContext struct {
	IndexedPaths           []string                   `json:"indexed_paths"`
	IndexedPathsComplete   bool                       `json:"indexed_paths_complete"`
	Sources                []ideationRepositorySource `json:"sources"`
	SourceCoverageComplete bool                       `json:"source_coverage_complete"`
	Commits                []ideationRepositoryCommit `json:"relevant_commits,omitempty"`
}

func ideationRepositoryIndexJSON(changed []map[string]any) string {
	metadata := ideationRepositoryIndex{Complete: true, Entries: make([]map[string]any, 0, len(changed))}
	for _, item := range changed {
		entry := make(map[string]any, len(item))
		for key, value := range item {
			if key != "excerpt" {
				entry[key] = value
			}
		}
		metadata.Entries = append(metadata.Entries, entry)
	}
	encoded := jsonText(metadata)
	for len(encoded) > ideationRepositoryContextLimit/2 && len(metadata.Entries) > 0 {
		metadata.Entries = metadata.Entries[:len(metadata.Entries)-1]
		metadata.Complete = false
		encoded = jsonText(metadata)
	}
	return encoded
}

type ideationRepositoryIndex struct {
	Entries  []map[string]any `json:"entries"`
	Complete bool             `json:"complete"`
}

type ideationRepositorySource struct {
	Path     string `json:"path"`
	Revision string `json:"revision"`
	Content  string `json:"content,omitempty"`
	Complete bool   `json:"complete"`
}

type ideationRepositoryCommit struct {
	Revision string `json:"revision"`
	Change   string `json:"change,omitempty"`
}

func buildIdeationRepositoryContext(snapshot *discoverySnapshot, index ctxengine.Index, budget int) ideationRepositoryContext {
	return buildIdeationRepositoryContextAt(context.Background(), snapshot.repositoryPath, snapshot, index, budget)
}

func buildIdeationRepositoryContextAt(ctx context.Context, repository string, snapshot *discoverySnapshot, index ctxengine.Index, budget int) ideationRepositoryContext {
	budget = min(max(budget, 0), ideationRepositoryContextLimit)
	base := buildIdeationRepositoryBaseContext(snapshot, index, budget)
	if len(base.Sources) == 0 || repository == "" || snapshot.Commit == "" {
		snapshot.implementationContext = base
		return base
	}
	paths := make([]string, 0, len(base.Sources))
	for _, source := range base.Sources {
		if source.Revision == snapshot.Commit && ctxengine.IsSourcePath(source.Path) && !implementationTestPath(source.Path) {
			paths = append(paths, source.Path)
		}
	}
	if len(paths) == 0 {
		snapshot.implementationContext = base
		return base
	}
	changes, err := policy.RelevantIdeationChanges(ctx, repository, snapshot.Commit, paths, ideationRepositoryHistoryLimit)
	if err != nil || len(changes) == 0 {
		// History is optional. A shallow repository or history read failure must
		// not reduce the complete current source already available to the model.
		snapshot.implementationContext = base
		return base
	}
	base.Commits = ideationChangesToContext(changes)
	for len(jsonText(base)) > budget && len(base.Commits) > 0 {
		base.Commits = base.Commits[:len(base.Commits)-1]
	}
	snapshot.implementationContext = base
	return base
}

const ideationRepositoryHistoryLimit = 4096

func ideationChangesToContext(changes []policy.IdeationChange) []ideationRepositoryCommit {
	commits := make([]ideationRepositoryCommit, 0, len(changes))
	for _, change := range changes {
		commits = append(commits, ideationRepositoryCommit{Revision: change.Revision, Change: change.Change})
	}
	return commits
}

func buildIdeationRepositoryBaseContext(snapshot *discoverySnapshot, index ctxengine.Index, budget int) ideationRepositoryContext {
	context := ideationRepositoryContext{IndexedPathsComplete: true, SourceCoverageComplete: true}
	if budget > ideationRepositoryContextLimit {
		budget = ideationRepositoryContextLimit
	}
	if budget < 0 {
		budget = 0
	}
	paths := ideationRepositorySourceOrder(*snapshot, index)
	for _, path := range paths {
		content, captured := snapshot.repositorySourceText[path]
		if !captured {
			context.SourceCoverageComplete = false
			continue
		}
		revision, evidenceExists := discoveryCodeEvidenceRevision(snapshot.Evidence, path)
		if !evidenceExists {
			revision, _ = discoveryEvidenceRevision(index, path, snapshot.Files[path])
			snapshot.Evidence = append(snapshot.Evidence, ctxengineEvidenceRef(path, revision))
		}
		candidate := ideationRepositorySource{Path: path, Revision: revision, Content: content, Complete: true}
		context.Sources = append(context.Sources, candidate)
		if len(jsonText(context)) > budget {
			context.Sources = context.Sources[:len(context.Sources)-1]
			context.SourceCoverageComplete = false
			if !evidenceExists {
				snapshot.Evidence = snapshot.Evidence[:len(snapshot.Evidence)-1]
			}
		}
	}
	for _, path := range sortedSnapshotPaths(snapshot.Files) {
		context.IndexedPaths = append(context.IndexedPaths, path)
		if len(jsonText(context)) > budget {
			context.IndexedPaths = context.IndexedPaths[:len(context.IndexedPaths)-1]
			context.IndexedPathsComplete = false
			break
		}
	}
	return context
}

// Use the same bounded paths and source text that the generation prompt receives.
func (context ideationRepositoryContext) memoryQuery() string {
	var query strings.Builder
	for _, path := range context.IndexedPaths {
		query.WriteString(path)
		query.WriteByte(' ')
	}
	for _, source := range context.Sources {
		query.WriteString(source.Path)
		query.WriteByte(' ')
		query.WriteString(source.Content)
		query.WriteByte(' ')
	}
	return query.String()
}

func discoveryCodeEvidenceRevision(evidence []model.EvidenceRef, path string) (string, bool) {
	for _, ref := range evidence {
		if ref.Kind == "code" && ref.Ref == path {
			return ref.Revision, true
		}
	}
	return "", false
}

func ctxengineEvidenceRef(path, revision string) model.EvidenceRef {
	return model.EvidenceRef{Kind: "code", Ref: path, Revision: revision, Summary: "Current indexed source for ideation"}
}

func ideationRepositorySourceOrder(snapshot discoverySnapshot, index ctxengine.Index) []string {
	ordered := make([]string, 0, len(index.Files))
	seen := make(map[string]bool, len(index.Files))
	var sampledFallback []string
	for _, item := range snapshot.CurrentRepository {
		if path, ok := item["path"].(string); ok {
			ordered, sampledFallback = appendIdeationSourcePath(ordered, sampledFallback, seen, index, path)
		}
	}
	for _, path := range snapshot.ExplorationAreas {
		ordered, sampledFallback = appendIdeationSourcePath(ordered, sampledFallback, seen, index, path)
	}
	remaining := make([]string, 0, len(index.Files)-len(ordered))
	remainingFallback := make([]string, 0)
	for path := range index.Files {
		remaining, remainingFallback = appendRemainingIdeationPath(remaining, remainingFallback, seen, path)
	}
	sort.Strings(remaining)
	sort.Strings(remainingFallback)
	ordered = append(ordered, remaining...)
	ordered = append(ordered, sampledFallback...)
	return append(ordered, remainingFallback...)
}

func appendIdeationSourcePath(ordered, fallback []string, seen map[string]bool, index ctxengine.Index, path string) ([]string, []string) {
	if _, exists := index.Files[path]; !exists || seen[path] {
		return ordered, fallback
	}
	seen[path] = true
	if ctxengine.IsSourcePath(path) {
		return append(ordered, path), fallback
	}
	return ordered, append(fallback, path)
}

func appendRemainingIdeationPath(source, fallback []string, seen map[string]bool, path string) ([]string, []string) {
	if seen[path] {
		return source, fallback
	}
	if ctxengine.IsSourcePath(path) {
		return append(source, path), fallback
	}
	return source, append(fallback, path)
}
