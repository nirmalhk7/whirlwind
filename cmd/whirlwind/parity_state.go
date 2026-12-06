package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"whirlwind/internal/store"
)

const (
	parityStateIdentity = "whirlwind-parity-v1\n"
	parityStateMarker   = "parity-v1.state"
)

func prepareFreshState(directory string) error {
	present, err := inspectParityState(directory)
	if err != nil || present {
		return err
	}
	marker := filepath.Join(directory, parityStateMarker)
	file, err := os.OpenFile(marker, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if os.IsExist(err) {
		return prepareFreshState(directory)
	}
	if err != nil {
		return err
	}
	_, writeErr := file.WriteString(parityStateIdentity)
	return errors.Join(writeErr, file.Sync(), file.Close())
}

// inspectParityState checks identity without creating the marker.
func inspectParityState(directory string) (bool, error) {
	if _, err := os.Lstat(filepath.Join(directory, inspectionOnlyMarker)); err == nil {
		return false, errors.New(inspectionOnlyMessage)
	} else if !os.IsNotExist(err) {
		return false, err
	}
	marker := filepath.Join(directory, parityStateMarker)
	info, err := os.Lstat(marker)
	if err == nil {
		if !info.Mode().IsRegular() {
			return false, errors.New("parity state marker must be a regular file")
		}
		content, err := os.ReadFile(marker)
		if err != nil {
			return false, err
		}
		if string(content) != parityStateIdentity {
			return false, errors.New("unrecognized application state identity")
		}
		return true, nil
	}
	if !os.IsNotExist(err) {
		return false, err
	}
	if _, err := os.Lstat(store.StateDatabasePath(directory)); err == nil {
		return false, fmt.Errorf("state directory predates parity-v1; select a fresh directory such as %s; existing database remains untouched", filepath.Join(directory, "parity-v1"))
	} else if !os.IsNotExist(err) {
		return false, err
	}
	return false, nil
}
