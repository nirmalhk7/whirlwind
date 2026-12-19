package main

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"

	ctxengine "whirlwind/internal/context"
	"whirlwind/internal/minilm"
	"whirlwind/internal/settingsfile"
	"whirlwind/internal/store"
)

const (
	localIdeaScreeningTimeout = 65 * time.Second
	localIdeaScreeningInputs  = 2
	localIdeaScreeningDims    = 384
)

func (c config) checkPrerequisites() error {
	if err := checkStatePaths(c.data); err != nil {
		return fmt.Errorf("state paths for %s: %w", c.data, err)
	}
	fmt.Printf("OK State paths and parity identity check: %s\n", c.data)

	result, err := checkSettingsPath(c.settings)
	if err != nil {
		return fmt.Errorf("selected settings %s: %w", c.settings, err)
	}
	fmt.Printf("OK Selected settings %s: %s\n", c.settings, result)
	fmt.Println(localIdeaScreeningStatusWithInstalled(context.Background(), localIdeaScreeningTimeout, minilm.Installed, minilm.Embed))
	return nil
}

func localIdeaScreeningStatusWithInstalled(ctx context.Context, timeout time.Duration, installed func() (bool, error), embed func(context.Context, []string) ([][]float64, error)) string {
	present, err := installed()
	if err != nil {
		return fmt.Sprintf("WARN Local idea screening model %s unavailable; ideation blocked: cannot inspect local installation: %v. Check local model directory permissions and rerun doctor.", minilm.ModelID, err)
	}
	if !present {
		return fmt.Sprintf("SKIP Local idea screening model %s: cosine checks skipped because the local model is absent; exact duplicate and repository checks remain active. Run `whirlwind setup` to install it.", minilm.ModelID)
	}
	return localIdeaScreeningStatus(ctx, timeout, embed)
}

func localIdeaScreeningStatus(ctx context.Context, timeout time.Duration, embed func(context.Context, []string) ([][]float64, error)) string {
	checkContext, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	inputs := []string{
		"Whirlwind local idea screening readiness probe.",
		"Whirlwind local idea screening readiness probe.",
	}
	vectors, err := embed(checkContext, inputs)
	if err == nil {
		err = validateIdeaScreeningVectors(vectors)
	}
	if err != nil {
		return fmt.Sprintf("WARN Local idea screening model %s unavailable; ideation blocked: %v. Restore valid model files under ~/.whirlwind/models/%s and rerun doctor; doctor never downloads it.", minilm.ModelID, err, minilm.ModelID)
	}
	return fmt.Sprintf("OK Local idea screening model %s: inference ready.", minilm.ModelID)
}

func validateIdeaScreeningVectors(vectors [][]float64) error {
	if len(vectors) != localIdeaScreeningInputs {
		return fmt.Errorf("expected %d inference vectors, got %d", localIdeaScreeningInputs, len(vectors))
	}
	for index, vector := range vectors {
		if len(vector) != localIdeaScreeningDims {
			return fmt.Errorf("inference vector %d has %d dimensions, expected %d", index+1, len(vector), localIdeaScreeningDims)
		}
		nonzero := false
		for _, value := range vector {
			if math.IsNaN(value) || math.IsInf(value, 0) {
				return fmt.Errorf("inference vector %d contains a non-finite value", index+1)
			}
			nonzero = nonzero || value != 0
		}
		if !nonzero {
			return fmt.Errorf("inference vector %d is zero", index+1)
		}
	}
	similarity := ctxengine.Cosine(vectors[0], vectors[1])
	if math.IsNaN(similarity) || math.IsInf(similarity, 0) || similarity < 0.999 {
		return fmt.Errorf("repeated-input cosine consistency %.6f is below 0.999", similarity)
	}
	return nil
}

func checkStatePaths(data string) error {
	for _, path := range []string{data, filepath.Join(data, "launcher"), filepath.Join(data, "runtime"), filepath.Join(data, "control")} {
		if err := checkWritableDirectory(path, true); err != nil {
			return err
		}
	}
	if _, err := inspectParityState(data); err != nil {
		return err
	}
	for _, path := range []string{filepath.Join(data, "whirlwind-supervisor.log"), filepath.Join(data, "server.lock"), store.StateDatabasePath(data)} {
		exists, err := regularFile(path)
		if err != nil {
			return err
		}
		if exists {
			if err = unix.Access(path, unix.W_OK); err != nil {
				return &os.PathError{Op: "check write access", Path: path, Err: err}
			}
		}
	}
	return nil
}

func checkSettingsPath(path string) (string, error) {
	exists, err := regularFile(path)
	if err != nil {
		return "", err
	}
	if exists {
		content, err := os.ReadFile(path)
		if err != nil {
			return "", err
		}
		return "YAML validated", settingsfile.ValidateFile(string(content))
	}
	return "file absent, parent directory is writable for first-start seeding", checkWritableDirectory(filepath.Dir(path), false)
}

func regularFile(path string) (bool, error) {
	info, err := os.Stat(path)
	if os.IsNotExist(err) {
		// A dangling symlink still occupies the path.
		if _, linkErr := os.Lstat(path); os.IsNotExist(linkErr) {
			return false, nil
		}
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() {
		return false, fmt.Errorf("%s must be a regular file", path)
	}
	return true, nil
}

func checkWritableDirectory(path string, allowMissing bool) error {
	info, err := os.Stat(path)
	if allowMissing && os.IsNotExist(err) {
		if _, linkErr := os.Lstat(path); os.IsNotExist(linkErr) {
			return checkWritableDirectory(filepath.Dir(path), true)
		}
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s must be a directory", path)
	}
	if err = unix.Access(path, unix.W_OK|unix.X_OK); err != nil {
		return &os.PathError{Op: "check write and search access", Path: path, Err: err}
	}
	return nil
}
