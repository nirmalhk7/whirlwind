package workflow

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"

	"whirlwind/internal/model"
)

type scopePath struct {
	name             string
	regular          bool
	oldMode, newMode string
}

func changedScopePaths(ctx context.Context, repo string, receipt model.LocalFinalization) ([]scopePath, error) {
	raw, err := flightGit(ctx, repo, receipt.Commit, "diff", "--raw", "-z", "--no-renames",
		"--no-ext-diff", "--no-textconv", "--no-relative", "--ignore-submodules=none", "-O"+os.DevNull,
		receipt.Base, receipt.Commit, "--")
	if err != nil {
		return nil, err
	}
	return parseScopePaths(raw)
}

func parseScopePaths(raw []byte) ([]scopePath, error) {
	var paths []scopePath
	pathBytes := 0
	for len(raw) != 0 {
		header, rest, ok := bytes.Cut(raw, []byte{0})
		name, tail, complete := bytes.Cut(rest, []byte{0})
		fields := strings.Fields(string(header))
		if !ok || !complete || len(name) == 0 || len(fields) != 5 || !strings.HasPrefix(fields[0], ":") {
			return nil, errors.New("invalid Git path metadata")
		}
		pathBytes += len(name)
		if len(paths) == maxScopeEntries || pathBytes > 64<<10 {
			return nil, errors.New("patch scope path limit exceeded")
		}
		oldMode, newMode := fields[0][1:], fields[1]
		paths = append(paths, scopePath{name: string(name), regular: scopeRegularMode(oldMode) && scopeRegularMode(newMode), oldMode: oldMode, newMode: newMode})
		raw = tail
	}
	slices.SortFunc(paths, func(a, b scopePath) int { return strings.Compare(a.name, b.name) })
	return paths, nil
}

func scopeRegularMode(mode string) bool {
	return mode == "000000" || mode == "100644" || mode == "100755"
}

type scopePathLink struct {
	id       string
	judgment string
	traces   []model.RequirementTrace
}

func scopePathLinks(paths []scopePath, judgments []model.RequirementResult) (map[string][]scopePathLink, bool) {
	known := make(map[string]bool, len(paths))
	for _, changed := range paths {
		known[changed.name] = flightPath(changed.name)
	}
	links := make(map[string][]scopePathLink)
	entries := 0
	for _, judgment := range judgments {
		byPath := make(map[string]scopePathLink)
		for _, ref := range judgment.Code {
			entries++
			if entries > maxScopeEntries {
				return nil, false
			}
			file := scopeCodePath(ref, known)
			if file != "" {
				byPath[file] = scopePathLink{}
			}
		}
		for _, trace := range judgment.Trace {
			entries += 1 + len(trace.Checks)
			if entries > maxScopeEntries {
				return nil, false
			}
			if known[trace.Path] {
				link := byPath[trace.Path]
				link.traces = append(link.traces, trace)
				byPath[trace.Path] = link
			}
		}
		for file, link := range byPath {
			link.id, link.judgment = judgment.ID, judgment.Status
			links[file] = append(links[file], link)
		}
	}
	return links, true
}

func scopeCodePath(ref string, known map[string]bool) string {
	if known[ref] {
		return ref
	}
	index := strings.LastIndexByte(ref, ':')
	if index > 0 && known[ref[:index]] {
		line, err := strconv.ParseUint(ref[index+1:], 10, 31)
		if err == nil && line > 0 {
			return ref[:index]
		}
	}
	return ""
}

func inspectScopePath(ctx context.Context, repo string, receipt model.LocalFinalization, changed scopePath, links []scopePathLink, verificationState string, proof flightVerification) model.PatchScopePath {
	file := changed.name
	row := model.PatchScopePath{Path: file, Kind: "unknown", Link: "unlinked"}
	if !flightPath(file) {
		row.Path = strconv.Quote(file)
		row.Questions = []string{"Which approved criterion accounts for this path with unusual Git metadata?"}
		return row
	}
	if changed.regular {
		row.Kind = scopePathKind(file)
	}
	var hunks []model.FlightHunk
	diffUnavailable := false
	if changed.regular && slices.ContainsFunc(links, func(link scopePathLink) bool { return len(link.traces) > 0 }) {
		patch, err := flightPathPatch(ctx, repo, receipt, file)
		diffUnavailable = err != nil
		for line := range bytes.SplitSeq(patch, []byte{'\n'}) {
			if !bytes.HasPrefix(line, []byte("@@ ")) {
				continue
			}
			if hunk := parseFlightHunk(line); hunk != nil {
				hunks = append(hunks, *hunk)
			}
		}
	}
	hasCheckGap, unresolvedJudgment, invalidTrace := false, false, false
	for _, link := range links {
		criterion, invalid := scopeCriterion(link, hunks, verificationState, proof)
		invalidTrace = invalidTrace || invalid
		row.Criteria = append(row.Criteria, criterion)
		if criterion.Link == "direct" {
			row.Link = "direct"
			unresolvedJudgment = unresolvedJudgment || criterion.Judgment != "pass"
			for _, check := range criterion.Checks {
				hasCheckGap = hasCheckGap || check.Status != "passed"
			}
		} else if row.Link == "unlinked" {
			row.Link = "indirect"
		}
	}
	switch row.Link {
	case "unlinked":
		row.Questions = append(row.Questions, "Which approved criterion explains this change?")
	case "indirect":
		row.Questions = append(row.Questions, "Which changed lines support the recorded criterion?")
	case "direct":
		if unresolvedJudgment {
			row.Questions = append(row.Questions, "What remains to be satisfied for the linked criterion?")
		}
		if hasCheckGap {
			row.Questions = append(row.Questions, "What exact-candidate evidence supports the links with missing, stale, or non-passing checks?")
		}
	}
	if diffUnavailable {
		row.Questions = append(row.Questions, "Can the recorded spans be inspected on the pinned diff?")
	} else if invalidTrace {
		row.Questions = append(row.Questions, "Do the recorded coordinates refer to changed lines on the stated side?")
	}
	return row
}

func scopeCriterion(link scopePathLink, hunks []model.FlightHunk, state string, proof flightVerification) (model.PatchScopeCriterion, bool) {
	criterion := model.PatchScopeCriterion{ID: link.id, Link: "indirect", Judgment: link.judgment}
	invalid := false
	for _, trace := range link.traces {
		if !scopeTraceMatches(trace, hunks) {
			invalid = true
			continue
		}
		criterion.Link = "direct"
		names := trace.Checks
		if len(names) == 0 {
			names = []string{""}
		}
		for _, name := range names {
			check := scopeCheckStatus(state, proof, name)
			if !slices.ContainsFunc(criterion.Checks, func(saved model.EvidenceCheckLink) bool {
				return saved.Status == check.Status && (saved.ResultIndex == nil && check.ResultIndex == nil ||
					saved.ResultIndex != nil && check.ResultIndex != nil && *saved.ResultIndex == *check.ResultIndex)
			}) {
				criterion.Checks = append(criterion.Checks, check)
			}
		}
	}
	return criterion, invalid
}

func scopeTraceMatches(trace model.RequirementTrace, hunks []model.FlightHunk) bool {
	if (trace.Side != "old" && trace.Side != "new") || trace.Start < 1 || trace.End < trace.Start {
		return false
	}
	for _, hunk := range hunks {
		start, count := flightHunkRange(hunk, trace.Side)
		if trace.Start >= start && trace.End-start < count {
			return true
		}
	}
	return false
}

func scopePathKind(file string) string {
	base := path.Base(file)
	for segment := range strings.SplitSeq(path.Dir(file), "/") {
		switch segment {
		case "fixtures", "testdata", "examples", "vendor":
			return "unknown"
		}
	}
	ext := path.Ext(base)
	switch {
	case strings.HasSuffix(base, "_test.go"), strings.HasPrefix(base, "test_") && ext == ".py",
		strings.HasSuffix(base, "_test.py"), scopeScriptTest(base, ext):
		return "test"
	case ext == ".md", ext == ".rst", ext == ".adoc":
		return "documentation"
	}
	switch ext {
	case ".go", ".py", ".js", ".mjs", ".cjs", ".ts", ".tsx", ".jsx", ".rs", ".swift", ".java", ".kt", ".c", ".h", ".cpp", ".sh":
		return "source"
	default:
		return "unknown"
	}
}

func scopeScriptTest(base, ext string) bool {
	switch ext {
	case ".js", ".mjs", ".cjs", ".jsx", ".ts", ".tsx":
		return strings.HasSuffix(base, ".test"+ext) || strings.HasSuffix(base, ".spec"+ext)
	default:
		return false
	}
}
