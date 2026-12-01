package store

import (
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
)

// OpenReadOnly inspects existing supervisor state without schema initialization, recovery,
// settings refreshes, or creation of a replacement database.
func OpenReadOnly(path string) (*Store, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	db, err := openInspectionDB(absolute, false)
	if err != nil {
		return nil, err
	}
	return &Store{DB: db, runLogs: newRunLogStorage(absolute)}, nil
}

func preflightStateSchema(path string) error {
	db, err := openInspectionDB(path, true)
	if err != nil {
		// mode=ro also reports a SQLite error for missing databases.
		if _, statErr := os.Stat(path); errors.Is(statErr, os.ErrNotExist) {
			return nil
		}
		return err
	}
	return db.Close()
}

func openInspectionDB(path string, allowEmpty bool) (*sql.DB, error) {
	dsn, err := sqliteURI(path, true)
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := checkStateSchema(db, allowEmpty); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

// Driver pragmas apply to every connection, including pool replacements.
func sqliteURI(path string, readOnly bool) (string, error) {
	query := url.Values{"_pragma": []string{"foreign_keys(1)", "busy_timeout(5000)"}}
	if readOnly {
		query.Set("mode", "ro")
	}
	uri := url.URL{Scheme: "file", RawQuery: query.Encode()}
	if path == ":memory:" && !readOnly {
		uri.Opaque = ":memory:"
	} else {
		absolute, err := filepath.Abs(path)
		if err != nil {
			return "", err
		}
		uri.Path = absolute
	}
	return uri.String(), nil
}
