package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func writeStateDirectory(ctx context.Context, source, destination string, fill func(string) error) error {
	parent, err := filepath.EvalSymlinks(filepath.Dir(destination))
	if err != nil {
		return fmt.Errorf("open destination parent: %w", err)
	}
	destination = filepath.Join(parent, filepath.Base(destination))
	relative, err := filepath.Rel(source, destination)
	if err != nil {
		return err
	}
	if relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return errors.New("destination must be outside the source directory")
	}
	if _, err := os.Lstat(destination); err == nil {
		return fmt.Errorf("destination already exists: %s", destination)
	} else if !os.IsNotExist(err) {
		return err
	}

	stage, err := os.MkdirTemp(parent, ".whirlwind-snapshot-")
	if err != nil {
		return err
	}
	defer func() {
		if stage != "" {
			_ = os.RemoveAll(stage)
		}
	}()
	if err := writeSnapshotFile(stage, inspectionOnlyMarker, inspectionOnlyMessage+"\n"); err != nil {
		return err
	}
	if err := fill(stage); err != nil {
		return err
	}
	if err := writeSnapshotFile(stage, snapshotParityMarker, parityStateIdentity); err != nil {
		return err
	}
	for _, path := range []string{filepath.Join(stage, stateDatabase), stage} {
		if err := syncSnapshotPath(path); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := publishSnapshot(stage, destination); err != nil {
		return fmt.Errorf("publish new destination %s: %w", destination, err)
	}
	stage = "" // Published directories are never cleaned up by this operation.
	if err := syncSnapshotPath(parent); err != nil {
		return fmt.Errorf("destination published at %s but parent sync failed: %w", destination, err)
	}
	return nil
}

func writeSnapshotFile(directory, name, content string) error {
	file, err := os.OpenFile(filepath.Join(directory, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, writeErr := file.WriteString(content)
	return errors.Join(writeErr, file.Sync(), file.Close())
}

func syncSnapshotPath(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(file.Sync(), file.Close())
}
