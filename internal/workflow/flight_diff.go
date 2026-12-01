package workflow

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"whirlwind/internal/model"
	"whirlwind/internal/process"
)

const maxFlightPatch = 8 << 20

var flightHunkHeader = regexp.MustCompile(`^@@ -([0-9]+)(?:,([0-9]+))? \+([0-9]+)(?:,([0-9]+))? @@`)

func flightObjectID(id string) bool {
	return (len(id) == 40 || len(id) == 64) && strings.IndexFunc(id, func(r rune) bool {
		return !(r >= 'a' && r <= 'f' || r >= '0' && r <= '9')
	}) == -1
}

func findFlightHunk(ctx context.Context, repo string, receipt model.LocalFinalization, query model.FlightQuery) (*model.FlightHunk, error) {
	if err := validateFlightTrees(ctx, repo, receipt); err != nil {
		return nil, err
	}
	revision := receipt.Commit
	if query.Side == "old" {
		revision = receipt.Base
	}
	// ls-tree treats the selector as a literal path, never a revision expression.
	entry, err := flightGit(ctx, repo, receipt.Commit, "ls-tree", "-z", revision, "--", query.Path)
	if err != nil {
		return nil, err
	}
	if !flightTextEntry(entry, query.Path) {
		return nil, nil
	}
	patch, err := flightPathPatch(ctx, repo, receipt, query.Path)
	if err != nil {
		return nil, err
	}
	return scanFlightHunk(patch, query), nil
}

func flightPathPatch(ctx context.Context, repo string, receipt model.LocalFinalization, file string) ([]byte, error) {
	return flightGit(ctx, repo, receipt.Commit, "diff", "--no-ext-diff", "--no-textconv", "--no-color", "--no-renames",
		"--no-relative", "--ignore-submodules=none", "--submodule=short", "-O"+os.DevNull,
		"--diff-algorithm=myers", "--no-indent-heuristic", "--unified=0", "--inter-hunk-context=0",
		"--output-indicator-new=+", "--output-indicator-old=-", "--output-indicator-context= ",
		receipt.Base, receipt.Commit, "--", file)
}

func validateFlightTrees(ctx context.Context, repo string, receipt model.LocalFinalization) error {
	commits := slices.Compact([]string{receipt.Commit, receipt.ReviewedCommit})
	for _, commit := range commits {
		tree, err := flightGit(ctx, repo, receipt.Commit, "rev-parse", "--verify", commit+"^{tree}")
		if err != nil || strings.TrimSpace(string(tree)) != receipt.Tree {
			return errors.New("recorded final and reviewed trees must match")
		}
		if _, err := flightGit(ctx, repo, receipt.Commit, "merge-base", "--is-ancestor", receipt.Base, commit); err != nil {
			return err
		}
	}
	return nil
}

func flightTextEntry(entry []byte, file string) bool {
	head, name, ok := bytes.Cut(bytes.TrimSuffix(entry, []byte{0}), []byte{'\t'})
	return ok && string(name) == file && bytes.Contains(head, []byte(" blob "))
}

func scanFlightHunk(patch []byte, query model.FlightQuery) *model.FlightHunk {
	reader := bufio.NewReader(bytes.NewReader(patch))
	for {
		line, err := reader.ReadSlice('\n')
		if bytes.HasPrefix(line, []byte("@@ ")) {
			if hunk := parseFlightHunk(line); hunk != nil {
				start, count := flightHunkRange(*hunk, query.Side)
				if query.Line >= start && query.Line-start < count {
					return hunk
				}
			}
		}
		// For a long source line, skip continuation fragments so the source
		// cannot be interpreted as a patch header.
		for errors.Is(err, bufio.ErrBufferFull) {
			_, err = reader.ReadSlice('\n')
		}
		if err != nil {
			return nil
		}
	}
}

func parseFlightHunk(line []byte) *model.FlightHunk {
	match := flightHunkHeader.FindSubmatch(line)
	if match == nil {
		return nil
	}
	var values [4]int
	for index, raw := range match[1:] {
		if len(raw) == 0 {
			values[index] = 1
			continue
		}
		n, err := strconv.ParseUint(string(raw), 10, 31)
		if err != nil {
			return nil
		}
		values[index] = int(n)
	}
	return &model.FlightHunk{OldStart: values[0], OldCount: values[1], NewStart: values[2], NewCount: values[3]}
}

func flightHunkRange(hunk model.FlightHunk, side string) (int, int) {
	if side == "old" {
		return hunk.OldStart, hunk.OldCount
	}
	return hunk.NewStart, hunk.NewCount
}

func flightGit(ctx context.Context, repo, commit string, args ...string) ([]byte, error) {
	cmd := process.Command(ctx, "git", append([]string{"--no-pager", "--literal-pathspecs", "-c", "core.attributesFile=" + os.DevNull}, args...)...)
	cmd.Dir = repo
	cmd.Env = slices.DeleteFunc(cmd.Env, func(entry string) bool { return strings.HasPrefix(entry, "GIT_") })
	cmd.Env = append(cmd.Env, "GIT_NO_REPLACE_OBJECTS=1", "GIT_NO_LAZY_FETCH=1", "GIT_OPTIONAL_LOCKS=0",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_ATTR_NOSYSTEM=1", "GIT_ATTR_SOURCE="+commit)
	var out flightGitOutput
	cmd.Stdout, cmd.Stderr = &out, io.Discard
	if err := process.Run(cmd); err != nil {
		return nil, errors.New("cannot read the pinned Git snapshot")
	}
	return out.buffer.Bytes(), nil
}

type flightGitOutput struct{ buffer bytes.Buffer }

func (b *flightGitOutput) Write(p []byte) (int, error) {
	if len(p) > maxFlightPatch-b.buffer.Len() {
		return 0, errors.New("flight recorder Git output exceeds the inspection limit")
	}
	return b.buffer.Write(p)
}
