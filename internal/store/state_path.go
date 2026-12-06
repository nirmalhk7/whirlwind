package store

import (
	"os"
	"path/filepath"
)

const StateDatabaseName = "index.db"
const LegacyStateDatabaseName = "whirlwind.db"

// StateDatabasePath keeps an existing state directory readable in place.
// New directories use index.db. Inspect the directory's identity before writing.
func StateDatabasePath(directory string) string {
	path := filepath.Join(directory, StateDatabaseName)
	if _, err := os.Lstat(path); os.IsNotExist(err) {
		legacy := filepath.Join(directory, LegacyStateDatabaseName)
		if _, err := os.Lstat(legacy); err == nil {
			return legacy
		}
	}
	return path
}
