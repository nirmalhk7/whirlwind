package policy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"regexp"
	"strconv"
	"strings"
)

const fingerprintManifestLimit = 128 << 10
const fingerprintTreeListLimit = 8 << 20

var fingerprintObjectID = regexp.MustCompile(`^(?:[a-f0-9]{40}|[a-f0-9]{64})$`)

type repoSnapshot struct {
	root, commit, tree string
	files              map[string]snapshotFile
}

type snapshotFile struct {
	object  string
	size    int64
	regular bool
}

func readRepositorySnapshot(ctx context.Context, root string) (repoSnapshot, error) {
	s := repoSnapshot{root: root, files: map[string]snapshotFile{}}
	prefix, err := s.git(ctx, 4096, "rev-parse", "--is-inside-work-tree", "--show-prefix")
	if err != nil || string(prefix) != "true\n\n" {
		return s, errors.New("onboarding requires the root directory of a local Git checkout")
	}
	if s.commit, err = s.revision(ctx, "HEAD^{commit}"); err != nil {
		return s, fmt.Errorf("onboarding needs a committed HEAD: %w", err)
	}
	if s.tree, err = s.revision(ctx, s.commit+"^{tree}"); err != nil {
		return s, err
	}
	raw, err := s.git(ctx, fingerprintTreeListLimit, "ls-tree", "-r", "-l", "-z", "--full-tree", s.tree)
	if err != nil {
		return s, fmt.Errorf("list committed repository tree: %w", err)
	}
	for entry := range bytes.SplitSeq(bytes.TrimSuffix(raw, []byte{0}), []byte{0}) {
		if len(entry) == 0 {
			continue
		}
		info, name, found := strings.Cut(string(entry), "\t")
		fields := strings.Fields(info)
		if !found || len(fields) != 4 || !fingerprintObjectID.MatchString(fields[2]) {
			return s, errors.New("unexpected Git tree entry")
		}
		if !fingerprintPath(name) {
			continue
		}
		file := snapshotFile{object: fields[2], regular: fields[1] == "blob" && (fields[0] == "100644" || fields[0] == "100755")}
		if file.regular {
			file.size, err = strconv.ParseInt(fields[3], 10, 64)
			if err != nil || file.size < 0 {
				return s, errors.New("unexpected Git blob size")
			}
		}
		s.files[name] = file
	}
	return s, nil
}

func fingerprintPath(name string) bool {
	if name == "." || !fs.ValidPath(name) || strings.ContainsAny(name, "\r\n\\") {
		return false
	}
	for part := range strings.SplitSeq(path.Dir(name), "/") {
		if part != "." && (strings.HasPrefix(part, ".") || ignoredFingerprintDirectory(part)) {
			return false
		}
	}
	return true
}

func ignoredFingerprintDirectory(name string) bool {
	switch name {
	case "vendor", "node_modules", "testdata", "__pycache__", "dist", "build", "coverage":
		return true
	}
	return false
}

func (s repoSnapshot) revision(ctx context.Context, expression string) (string, error) {
	raw, err := s.git(ctx, 256, "rev-parse", "--verify", expression)
	if err != nil {
		return "", err
	}
	id := strings.TrimSpace(string(raw))
	if !fingerprintObjectID.MatchString(id) {
		return "", errors.New("Git did not return a full object ID")
	}
	return id, nil
}

func (s repoSnapshot) git(ctx context.Context, limit int, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", s.root}, args...)...)
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_NO_LAZY_FETCH=1", "GIT_NO_REPLACE_OBJECTS=1", "GIT_ALLOW_PROTOCOL=",
		"GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0",
	}
	out := boundedGitOutput{remaining: limit}
	cmd.Stdout, cmd.Stderr = &out, io.Discard
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("read-only git %s failed: %w", args[0], err)
	}
	return out.Bytes(), nil
}

type boundedGitOutput struct {
	bytes.Buffer
	remaining int
}

func (w *boundedGitOutput) Write(p []byte) (int, error) {
	if len(p) > w.remaining {
		return 0, errors.New("onboarding Git output exceeds its size limit")
	}
	w.remaining -= len(p)
	return w.Buffer.Write(p)
}
