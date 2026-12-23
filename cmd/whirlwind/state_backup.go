package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"

	"whirlwind/internal/store"
)

const (
	stateDatabase         = store.LegacyStateDatabaseName // Existing backup format filename.
	snapshotManifest      = "manifest.sha256"
	snapshotMembers       = "members.json"
	snapshotParityMarker  = "snapshot-parity.state"
	snapshotFormat        = "whirlwind-sqlite-backup-v1\n"
	snapshotFormatV2      = "whirlwind-sqlite-backup-v2\n"
	inspectionOnlyMarker  = "inspection-only.state"
	inspectionOnlyMessage = "SQLite backup state is inspection only: external recovery files were not captured; supervisor startup is blocked."
)

func runStateCommand(ctx context.Context, args []string) error {
	if len(args) == 2 && args[0] == "verification-log-jobs" {
		return writeVerificationLogJobs(ctx, args[1], os.Stdout)
	}
	if len(args) == 2 && args[0] == "storage" {
		report, err := previewStateStorage(ctx, args[1])
		if err != nil {
			return err
		}
		encoder := json.NewEncoder(os.Stdout)
		encoder.SetIndent("", "  ")
		return encoder.Encode(report)
	}
	if len(args) != 3 || (args[0] != "backup" && args[0] != "restore") {
		return errors.New("expected state backup|restore SOURCE NEW_DIRECTORY or state storage DATA_DIRECTORY")
	}
	source, err := filepath.EvalSymlinks(args[1])
	if err != nil {
		return fmt.Errorf("open state source: %w", err)
	}
	if err = writeStateDirectory(ctx, source, args[2], func(stage string) error {
		if args[0] == "backup" {
			return backupSQLite(ctx, source, stage)
		}
		return restoreSQLite(ctx, source, stage)
	}); err != nil {
		return err
	}
	fmt.Printf("SQLite %s complete at %s (inspection only)\n", args[0], args[2])
	if args[0] == "restore" {
		fmt.Printf("%s: resumption blocked; see %s in the restored directory\n", incompleteRecoverySet, recoveryReportName)
	}
	return nil
}

func backupSQLite(ctx context.Context, source, stage string) (err error) {
	present, err := inspectParityState(source)
	if err != nil {
		return err
	}
	if !present {
		return fmt.Errorf("missing state identity %s", parityStateMarker)
	}
	path := store.StateDatabasePath(source)
	if err := checkSQLiteSource(path); err != nil {
		return err
	}
	state, err := store.OpenReadOnly(path)
	if err != nil {
		return fmt.Errorf("open source SQLite state: %w", err)
	}
	defer func() { err = errors.Join(err, state.Close()) }()
	target := filepath.Join(stage, stateDatabase)
	if err := state.WriteSQLiteSnapshot(ctx, target); err != nil {
		return err
	}
	if err := os.Chmod(target, 0600); err != nil {
		return err
	}
	if err := checkSnapshotDatabase(ctx, target); err != nil {
		return err
	}
	if err := writeApprovedPlanMembers(ctx, target, stage); err != nil {
		return err
	}
	sum, err := hashSnapshot(ctx, target, io.Discard)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(filepath.Join(stage, snapshotMembers)); err == nil {
		membersSum, err := hashSnapshot(ctx, filepath.Join(stage, snapshotMembers), io.Discard)
		if err != nil {
			return err
		}
		return writeSnapshotFile(stage, snapshotManifest, snapshotFormatV2+sum+"\n"+membersSum+"\n")
	} else if !os.IsNotExist(err) {
		return err
	}
	return writeSnapshotFile(stage, snapshotManifest, snapshotFormat+sum+"\n")
}

func restoreSQLite(ctx context.Context, backup, stage string) error {
	marker, err := readSnapshotMetadata(filepath.Join(backup, snapshotParityMarker), len(parityStateIdentity))
	if err != nil {
		return err
	}
	if marker != parityStateIdentity {
		return errors.New("unrecognized backup parity state identity")
	}
	expected, expectedMembers, err := readBackupManifest(backup)
	if err != nil {
		return err
	}
	target := filepath.Join(stage, stateDatabase)
	file, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	actual, copyErr := hashSnapshot(ctx, filepath.Join(backup, stateDatabase), file)
	if err := errors.Join(copyErr, file.Close()); err != nil {
		return err
	}
	if actual != expected {
		return errors.New("SQLite backup checksum mismatch for whirlwind.db")
	}
	if err := checkMembersManifest(ctx, backup, expectedMembers); err != nil {
		return err
	}
	capturedPlans, err := restoreSnapshotMembers(ctx, backup, stage, target)
	if err != nil {
		return err
	}
	return writeRecoveryReportWithMembers(ctx, stage, target, capturedPlans)
}

func readBackupManifest(backup string) (databaseHash, membersHash string, err error) {
	manifest, err := readSnapshotMetadata(filepath.Join(backup, snapshotManifest), len(snapshotFormatV2)+sha256.Size*4+2)
	if err != nil {
		return "", "", err
	}
	if len(manifest) == len(snapshotFormat)+sha256.Size*2+1 && strings.HasPrefix(manifest, snapshotFormat) && strings.HasSuffix(manifest, "\n") {
		return manifest[len(snapshotFormat) : len(manifest)-1], "", nil
	}
	if len(manifest) != len(snapshotFormatV2)+sha256.Size*4+2 || !strings.HasPrefix(manifest, snapshotFormatV2) || !strings.HasSuffix(manifest, "\n") {
		return "", "", errors.New("invalid SQLite backup manifest")
	}
	parts := strings.Split(strings.TrimPrefix(manifest, snapshotFormatV2), "\n")
	if len(parts) != 3 || parts[2] != "" {
		return "", "", errors.New("invalid SQLite backup manifest")
	}
	return parts[0], parts[1], nil
}

func checkMembersManifest(ctx context.Context, backup, expected string) error {
	path := filepath.Join(backup, snapshotMembers)
	if expected == "" {
		if _, err := os.Lstat(path); err == nil {
			return errors.New("state members manifest is not covered by SQLite backup manifest")
		} else if !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	actual, err := hashSnapshot(ctx, path, io.Discard)
	if err != nil {
		return err
	}
	if actual != expected {
		return errors.New("state members manifest checksum mismatch")
	}
	return nil
}

func checkSQLiteSource(path string) error {
	file, err := openSnapshotFile(path)
	if err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		sidecar := path + suffix
		info, err := os.Lstat(sidecar)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("SQLite sidecar %s must be a regular file", sidecar)
		}
	}
	return nil
}

func checkSnapshotDatabase(ctx context.Context, path string) (err error) {
	state, err := store.OpenReadOnly(path)
	if err != nil {
		return fmt.Errorf("open SQLite snapshot: %w", err)
	}
	defer func() { err = errors.Join(err, state.Close()) }()
	return state.CheckSQLiteSnapshot(ctx)
}

func readSnapshotMetadata(path string, limit int) (value string, err error) {
	file, err := openSnapshotFile(path)
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	body, err := io.ReadAll(io.LimitReader(file, int64(limit)+1))
	if err == nil && len(body) > limit {
		return "", fmt.Errorf("backup metadata is too large: %s", filepath.Base(path))
	}
	return string(body), err
}

func openSnapshotFile(path string) (*os.File, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("open required state file %s: %w", filepath.Base(path), err)
	}
	info, err := file.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = fmt.Errorf("required state file %s must be a regular file", filepath.Base(path))
	}
	if err != nil {
		return nil, errors.Join(err, file.Close())
	}
	return file, nil
}

func hashSnapshot(ctx context.Context, path string, destination io.Writer) (sum string, err error) {
	file, err := openSnapshotFile(path)
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	hash := sha256.New()
	_, err = io.Copy(io.MultiWriter(destination, hash), snapshotReader{ctx: ctx, file: file})
	return hex.EncodeToString(hash.Sum(nil)), err
}

type snapshotReader struct {
	ctx  context.Context
	file *os.File
}

func (r snapshotReader) Read(bytes []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.file.Read(bytes)
}
