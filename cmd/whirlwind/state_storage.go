package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"golang.org/x/sys/unix"

	"whirlwind/internal/process"
	"whirlwind/internal/store"
)

type stateUsage struct {
	RegularFiles    int64 `json:"regular_files"`
	LogicalBytes    int64 `json:"logical_bytes"`
	AllocatedBytes  int64 `json:"allocated_bytes"`
	ExcludedEntries int64 `json:"excluded_entries"`
}

type stateRetentionEntry struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
	stateUsage
}

type stateStorageReport struct {
	Temporary     process.TemporaryReport `json:"temporary"`
	DataDirectory string                  `json:"data_directory"`
	Usage         stateUsage              `json:"usage"`
	Retain        []stateRetentionEntry   `json:"retain"`
	CleanupStatus string                  `json:"cleanup_status"`
}

func previewStateStorage(ctx context.Context, source string) (stateStorageReport, error) {
	source, err := filepath.EvalSymlinks(source)
	if err != nil {
		return stateStorageReport{}, fmt.Errorf("open state directory: %w", err)
	}
	fd, err := unix.Open(source, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return stateStorageReport{}, fmt.Errorf("open state directory %q: %w", source, err)
	}
	root := os.NewFile(uintptr(fd), source)
	defer root.Close()

	names, err := root.Readdirnames(-1)
	if err != nil {
		return stateStorageReport{}, err
	}
	sort.Strings(names)
	report := stateStorageReport{
		DataDirectory: source,
		Retain:        make([]stateRetentionEntry, 0, len(names)),
		CleanupStatus: "All entries are retained until recovery dependencies can be verified.",
	}
	for _, name := range names {
		entry := stateRetentionEntry{Path: name, Reason: stateRetentionReason(name)}
		if err := measureStateEntry(ctx, root, name, &entry.stateUsage); err != nil {
			return stateStorageReport{}, err
		}
		report.Usage.RegularFiles += entry.RegularFiles
		report.Usage.LogicalBytes += entry.LogicalBytes
		report.Usage.AllocatedBytes += entry.AllocatedBytes
		report.Usage.ExcludedEntries += entry.ExcludedEntries
		report.Retain = append(report.Retain, entry)
	}
	report.Temporary, err = process.TemporaryStorage(filepath.Join(source, "processes"))
	return report, err
}

func measureStateEntry(ctx context.Context, parent *os.File, name string, usage *stateUsage) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	fd := int(parent.Fd())
	path := filepath.Join(parent.Name(), name)
	var stat unix.Stat_t
	if err := unix.Fstatat(fd, name, &stat, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return fmt.Errorf("measure state entry %q: %w", path, err)
	}
	switch stat.Mode & unix.S_IFMT {
	case unix.S_IFREG:
		usage.RegularFiles++
		usage.LogicalBytes += stat.Size
		usage.AllocatedBytes += int64(stat.Blocks) * 512
		return nil
	case unix.S_IFDIR:
		childFD, err := unix.Openat(fd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			return fmt.Errorf("open state directory %q: %w", path, err)
		}
		child := os.NewFile(uintptr(childFD), path)
		defer child.Close()
		names, err := child.Readdirnames(-1)
		if err != nil {
			return err
		}
		for _, childName := range names {
			if err := measureStateEntry(ctx, child, childName, usage); err != nil {
				return err
			}
		}
	default:
		usage.ExcludedEntries++
	}
	return nil
}

func stateRetentionReason(name string) string {
	switch name {
	case stateDatabase, stateDatabase + "-wal", stateDatabase + "-shm", stateDatabase + "-journal",
		store.StateDatabaseName, store.StateDatabaseName + "-wal", store.StateDatabaseName + "-shm", store.StateDatabaseName + "-journal":
		return "SQLite state and journals can contain active work, approvals, budget records, and evidence."
	case parityStateMarker, inspectionOnlyMarker, snapshotParityMarker, snapshotManifest, recoveryReportName:
		return "State identity, backup integrity, or startup guard."
	case "plans", "worktrees":
		return "Plan documents and Git state can be required to recover paused work."
	case "control", "launcher", "processes", "runtime", "server.lock":
		return "Supervisor files can belong to a live runtime or be needed for recovery."
	default:
		return "Recovery dependencies and operator ownership have not been verified."
	}
}
