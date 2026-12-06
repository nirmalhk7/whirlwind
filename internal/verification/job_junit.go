package verification

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// ReadJobResultEvidence restores the full streams and, for an approved Jest
// reporter, uses its retained JUnit file as the structured test output.
func ReadJobResultEvidence(manifest JobManifest, index int, result JobResult) (Result, error) {
	raw := result.Result
	if index < 0 || index >= len(manifest.Commands) {
		return raw, errors.New("check evidence does not match a manifest command")
	}
	var err error
	raw.Output, raw.Diagnostics, err = ReadJobStreams(manifest.Root, index)
	if err != nil || (result.Status != "pass" && result.Status != "fail") {
		return raw, err
	}
	command := manifest.Commands[index]
	directory := command.Environment["JEST_JUNIT_OUTPUT_DIR"]
	if directory == "" {
		return raw, nil
	}
	name := command.Environment["JEST_JUNIT_OUTPUT_NAME"]
	if name == "" {
		name = "jest-junit.xml"
	}
	path := filepath.Join(directory, name)
	if !filepath.IsLocal(path) || filepath.Base(name) != name || !declaredArtifactPath(path, command.OutputPaths) {
		return raw, errors.New("Jest JUnit report is outside the declared check outputs")
	}
	for _, artifact := range result.Artifacts {
		if artifact.Path == path {
			raw.Output, err = readRetainedJUnit(manifest.Root, index, artifact)
			return raw, err
		}
	}
	return raw, errors.New("Jest check omitted its declared JUnit report")
}

func readRetainedJUnit(directory string, index int, artifact CommandArtifact) (string, error) {
	const limit = 1 << 20
	if artifact.Kind != "file" || artifact.Bytes <= 0 || artifact.Bytes > limit ||
		artifact.Location != artifactLocation(index, artifact.Path) {
		return "", errors.New("invalid retained JUnit artifact")
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()
	info, err := root.Lstat(artifact.Location)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Size() != artifact.Bytes {
		return "", errors.New("retained JUnit artifact changed")
	}
	file, err := root.Open(artifact.Location)
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()
	content, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return "", err
	}
	if int64(len(content)) != artifact.Bytes || fmt.Sprintf("%x", sha256.Sum256(content)) != artifact.SHA256 {
		return "", errors.New("retained JUnit artifact changed")
	}
	return string(content), nil
}
