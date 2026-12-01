package main

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"whirlwind/internal/store"
)

func TestParityExplicitLegacyStateIsRejectedBeforeRecovery(t *testing.T) {
	directory := t.TempDir()
	database, err := store.Open(filepath.Join(directory, "whirlwind.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := database.Put(context.Background(), "tasks", "old-work", map[string]string{"stage": "running"}, 0); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	configuration := config{data: directory}
	opened, lock, err := configuration.openState()
	if opened != nil {
		_ = opened.Close()
	}
	if lock != nil {
		_ = lock.Close()
	}
	if err == nil {
		t.Fatal("explicit data path resumed legacy database without fresh-state cutover")
	}
	if _, err := os.Stat(filepath.Join(directory, "parity-v1.state")); !os.IsNotExist(err) {
		t.Fatalf("legacy directory marked as new state: %v", err)
	}
}

func TestParityFutureSchemaIsRejectedBeforeProcessRecovery(t *testing.T) {
	directory := t.TempDir()
	originalRegistry := filepath.Join(t.TempDir(), "registry")
	t.Setenv("WHIRLWIND_PROCESS_REGISTRY", originalRegistry)
	if err := prepareFreshState(directory); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "whirlwind.db")
	database, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := database.Exec("PRAGMA user_version=99")
	if err := database.Close(); err != nil || writeErr != nil {
		t.Fatalf("fixture database: set version: %v, close: %v", writeErr, err)
	}
	opened, lock, err := (config{data: directory}).openState()
	if opened != nil {
		_ = opened.Close()
	}
	if lock != nil {
		_ = lock.Close()
	}
	if opened != nil || err == nil || !strings.Contains(err.Error(), "version 99") {
		t.Fatalf("future schema opened or wrong diagnostic: %v", err)
	}
	if got := os.Getenv("WHIRLWIND_PROCESS_REGISTRY"); got != originalRegistry {
		t.Fatalf("unsupported state entered process recovery: %s", got)
	}
}
