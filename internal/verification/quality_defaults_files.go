package verification

import (
	"crypto/rand"
	"errors"
	"io"
	"os"
	"path/filepath"

	"whirlwind/internal/policy"
)

func openDefaultQualityRoot(repository, destination string) (*os.Root, error) {
	source, err := filepath.EvalSymlinks(repository)
	if err != nil {
		return nil, err
	}
	canonical, err := policy.CanonicalQualityRoot(destination)
	if err != nil {
		return nil, err
	}
	if qualityPathsOverlap(source, canonical) {
		return nil, errors.New("external quality directory must be separate from source")
	}
	if err := os.MkdirAll(destination, 0700); err != nil {
		return nil, err
	}
	canonical, err = policy.CanonicalQualityRoot(destination)
	if err != nil {
		return nil, err
	}
	if qualityPathsOverlap(source, canonical) {
		return nil, errors.New("external quality directory changed into source")
	}
	return os.OpenRoot(canonical)
}

func qualityPathsOverlap(left, right string) bool {
	inside := func(parent, child string) bool {
		relative, err := filepath.Rel(parent, child)
		return err == nil && (relative == "." || filepath.IsLocal(relative))
	}
	return inside(left, right) || inside(right, left)
}

func publishDefaultQualityFile(root *os.Root, path, content string) (string, error) {
	if err := root.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return "", err
	}
	temporary := filepath.Join(filepath.Dir(path), ".whirlwind-default-"+rand.Text())
	file, err := root.OpenFile(temporary, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Remove(temporary) }()
	_, writeErr := file.WriteString(content)
	if err := errors.Join(writeErr, file.Sync(), file.Close()); err != nil {
		return "", err
	}
	if err := root.Link(temporary, path); err != nil && !os.IsExist(err) {
		return "", err
	}
	if err := checkQualityTarget(root, path, true); err != nil {
		return "", err
	}
	retained, err := root.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = retained.Close() }()
	raw, err := io.ReadAll(io.LimitReader(retained, (1<<20)+1))
	return string(raw), err
}
