package workflow

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const (
	maxReuseDependencyFiles = 32
	maxReuseDependencyBytes = 1 << 20
)

// Dependency files may contain sensitive values. A process-local key makes
// stored fingerprints unusable for offline guessing and forces a rerun after
// a supervisor restart.
var reuseDependencyKey = sync.OnceValue(func() [32]byte {
	var key [32]byte
	rand.Read(key[:])
	return key
})

func dependencyEvidence(worktree string, names []string) (string, bool) {
	if len(names) == 0 {
		return "", true
	}
	if len(names) > maxReuseDependencyFiles {
		return "", false
	}
	root, err := os.OpenRoot(worktree)
	if err != nil {
		return "", false
	}
	defer func() { _ = root.Close() }()

	key := reuseDependencyKey()
	type dependency struct {
		Digest string
		Mode   os.FileMode
	}
	dependencies := make(map[string]dependency, len(names))
	for _, name := range names {
		path, ok := reuseDependencyPath(root, name)
		if !ok {
			return "", false
		}
		if _, duplicate := dependencies[name]; duplicate {
			return "", false
		}
		digest, mode, ok := dependencyFileEvidence(root, path, key[:])
		if !ok {
			return "", false
		}
		dependencies[name] = dependency{Digest: digest, Mode: mode}
	}
	return evidenceDigest(dependencies), true
}

func reuseDependencyPath(root *os.Root, name string) (string, bool) {
	path, err := filepath.Localize(name)
	if err != nil || path == "." {
		return "", false
	}
	for _, part := range strings.Split(name, "/") {
		if strings.EqualFold(part, ".git") {
			return "", false
		}
	}
	for parent := filepath.Dir(path); parent != "."; parent = filepath.Dir(parent) {
		info, err := root.Lstat(parent)
		if err != nil || !info.IsDir() {
			return "", false
		}
	}
	return path, true
}

func dependencyFileEvidence(root *os.Root, path string, key []byte) (string, os.FileMode, bool) {
	file, info, err := openCodingSnapshotFile(root, path)
	if err != nil || file == nil {
		return "", 0, false
	}
	defer func() { _ = file.Close() }()
	if info.Size() > maxReuseDependencyBytes {
		return "", 0, false
	}
	digest := hmac.New(sha256.New, key)
	size, err := io.Copy(digest, io.LimitReader(file, maxReuseDependencyBytes+1))
	if err != nil || size != info.Size() {
		return "", 0, false
	}
	after, err := root.Lstat(path)
	if err != nil || !os.SameFile(info, after) || info.Mode() != after.Mode() ||
		info.Size() != after.Size() || !info.ModTime().Equal(after.ModTime()) {
		return "", 0, false
	}
	return hex.EncodeToString(digest.Sum(nil)), info.Mode(), true
}
