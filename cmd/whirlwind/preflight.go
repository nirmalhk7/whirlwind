package main

import (
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"

	"whirlwind/internal/settingsfile"
	"whirlwind/internal/store"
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
