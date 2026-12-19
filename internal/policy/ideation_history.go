package policy

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
)

const (
	ideationHistoryMaxCommits = 12
	ideationHistoryMaxPaths   = 128
	ideationBlameBudget       = 32 << 20
	ideationChangeByteLimit   = 2048
	ideationChangeRangeLimit  = 128
)

// IdeationChange maps a reachable implementation revision to lines that still
// exist in the pinned source. Change contains paths and line ranges only.
type IdeationChange struct {
	Revision string
	Change   string
}

// RelevantIdeationCommits returns reachable commits touching only the captured
// paths. Git subjects and patch text are never read.
func RelevantIdeationCommits(ctx context.Context, repository, revision string, paths []string, limit int) ([]string, error) {
	if limit <= 0 || len(paths) == 0 {
		return []string{}, nil
	}
	paths, err := ideationHistoryPaths(paths)
	if err != nil {
		return nil, err
	}
	if len(paths) > ideationHistoryMaxPaths {
		return nil, fmt.Errorf("captured ideation source path count exceeds history limit")
	}
	limit = min(limit, ideationHistoryMaxCommits)
	snapshot, resolved, err := ideationHistorySnapshot(ctx, repository, revision)
	if err != nil {
		return nil, err
	}
	args := []string{"--literal-pathspecs", "log", "--format=%H", "--max-count=" + strconv.Itoa(limit), resolved, "--"}
	args = append(args, paths...)
	raw, err := snapshot.git(ctx, ideationHistoryMaxCommits*65, args...)
	if err != nil {
		return nil, err
	}
	commits := make([]string, 0, min(limit, 32))
	for _, line := range bytes.Split(raw, []byte{'\n'}) {
		commit := strings.TrimSpace(string(line))
		if commit == "" {
			continue
		}
		if !fingerprintObjectID.MatchString(commit) {
			return nil, fmt.Errorf("Git returned an invalid ideation history revision")
		}
		commits = append(commits, commit)
	}
	return commits, nil
}

// RelevantIdeationChanges returns current-source line ranges attributed to
// reachable historical revisions. It never returns commit subjects or line
// contents, so removed or reverted secret values cannot enter the result.
func RelevantIdeationChanges(ctx context.Context, repository, revision string, paths []string, limit int) ([]IdeationChange, error) {
	commits, err := RelevantIdeationCommits(ctx, repository, revision, paths, limit)
	if err != nil || len(commits) == 0 {
		return []IdeationChange{}, err
	}
	paths, err = ideationHistoryPaths(paths)
	if err != nil {
		return nil, err
	}
	if len(paths) > ideationHistoryMaxPaths {
		return nil, fmt.Errorf("captured ideation source path count exceeds history limit")
	}
	snapshot, resolved, err := ideationHistorySnapshot(ctx, repository, revision)
	if err != nil {
		return nil, err
	}
	wanted := make(map[string]bool, len(commits))
	for _, commit := range commits {
		wanted[commit] = true
	}
	linesByRevision := make(map[string]map[string][]int, len(commits))
	remaining := ideationBlameBudget
	for _, file := range paths {
		if remaining <= 0 {
			break
		}
		args := []string{"--literal-pathspecs", "blame", "--root", "--no-textconv", "--line-porcelain", resolved, "--", file}
		raw, err := snapshot.git(ctx, remaining, args...)
		if err != nil {
			return nil, err
		}
		remaining -= len(raw)
		for revision, lineNumbers := range ideationBlamedLines(raw, wanted) {
			if linesByRevision[revision] == nil {
				linesByRevision[revision] = map[string][]int{}
			}
			linesByRevision[revision][file] = append(linesByRevision[revision][file], lineNumbers...)
		}
	}
	changes := make([]IdeationChange, 0, min(limit, len(commits)))
	for _, commit := range commits {
		fileLines := linesByRevision[commit]
		if len(fileLines) == 0 {
			continue
		}
		files := slices.Collect(maps.Keys(fileLines))
		slices.Sort(files)
		parts := make([]string, 0, len(files))
		changeBytes := 0
		for _, file := range files {
			slices.Sort(fileLines[file])
			ranges := ideationLineRanges(fileLines[file])
			part := file + ":" + ranges
			if changeBytes+len(part) > ideationChangeByteLimit {
				break
			}
			parts = append(parts, part)
			changeBytes += len(part) + len("; ")
		}
		changes = append(changes, IdeationChange{Revision: commit, Change: strings.Join(parts, "; ")})
		if len(changes) >= limit {
			break
		}
	}
	return changes, nil
}

func ideationHistorySnapshot(ctx context.Context, repository, revision string) (repoSnapshot, string, error) {
	snapshot := repoSnapshot{root: repository}
	if !fingerprintObjectID.MatchString(revision) {
		return snapshot, "", fmt.Errorf("ideation history requires a full pinned Git revision")
	}
	resolved, err := snapshot.revision(ctx, revision+"^{commit}")
	if err != nil {
		return snapshot, "", err
	}
	return snapshot, resolved, nil
}

func ideationHistoryPaths(paths []string) ([]string, error) {
	unique := make(map[string]bool, len(paths))
	for _, file := range paths {
		if !fingerprintPath(file) || len(file) > 1024 || strings.ContainsAny(file, "\x00\r\n") {
			return nil, fmt.Errorf("invalid captured ideation source path")
		}
		unique[file] = true
	}
	valid := make([]string, 0, len(unique))
	for file := range unique {
		valid = append(valid, file)
	}
	slices.Sort(valid)
	return valid, nil
}

func ideationBlamedLines(raw []byte, wanted map[string]bool) map[string][]int {
	lines := bytes.Split(raw, []byte{'\n'})
	result := map[string][]int{}
	for index := 0; index < len(lines); {
		fields := strings.Fields(string(lines[index]))
		if len(fields) < 3 || !fingerprintObjectID.MatchString(strings.TrimPrefix(fields[0], "^")) {
			index++
			continue
		}
		revision := strings.TrimPrefix(fields[0], "^")
		lineNumber, err := strconv.Atoi(fields[2])
		if err != nil || lineNumber <= 0 {
			index++
			continue
		}
		index++
		for index < len(lines) && !bytes.HasPrefix(lines[index], []byte{'\t'}) {
			index++
		}
		if index < len(lines) {
			index++
		}
		if wanted[revision] {
			result[revision] = append(result[revision], lineNumber)
		}
	}
	return result
}

func ideationLineRanges(lines []int) string {
	if len(lines) == 0 {
		return ""
	}
	parts := make([]string, 0, len(lines))
	start, previous := lines[0], lines[0]
	for _, line := range lines[1:] {
		if line == previous || line == previous+1 {
			previous = line
			continue
		}
		parts = append(parts, formatIdeationLineRange(start, previous))
		if len(parts) >= ideationChangeRangeLimit {
			return strings.Join(parts, ",")
		}
		start, previous = line, line
	}
	parts = append(parts, formatIdeationLineRange(start, previous))
	return strings.Join(parts, ",")
}

func formatIdeationLineRange(start, end int) string {
	if start == end {
		return strconv.Itoa(start)
	}
	return strconv.Itoa(start) + "-" + strconv.Itoa(end)
}
