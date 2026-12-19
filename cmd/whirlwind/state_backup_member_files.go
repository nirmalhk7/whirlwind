package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

func ensureMemberParents(root, relative string) error {
	current := root
	for _, part := range strings.Split(filepath.Dir(relative), string(filepath.Separator)) {
		if part == "" || part == "." {
			continue
		}
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if err != nil {
			return err
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("state member parent %s must be a directory", filepath.Base(current))
		}
	}
	return nil
}

func approvedPlanMemberPath(planID string, version int) string {
	identity := sha256.Sum256([]byte(planID))
	return filepath.Join("members", "approved-plans", hex.EncodeToString(identity[:]), fmt.Sprintf("%d.md", version))
}

func writeSnapshotBytes(root, relative string, body []byte) error {
	path := filepath.Join(root, relative)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, writeErr := file.Write(body)
	if err := errors.Join(writeErr, file.Sync(), file.Close()); err != nil {
		return err
	}
	return syncSnapshotPath(filepath.Dir(path))
}

func copyVerifiedMember(ctx context.Context, source, target, expected string) (err error) {
	file, err := openSnapshotFile(source)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
		return err
	}
	var stat unix.Stat_t
	if err := unix.Fstat(int(file.Fd()), &stat); err != nil {
		return err
	}
	if stat.Nlink != 1 {
		return errors.New("state member must not be a hard link")
	}
	output, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	hash := sha256.New()
	_, copyErr := io.Copy(io.MultiWriter(output, hash), snapshotReader{ctx: ctx, file: file})
	actual := hex.EncodeToString(hash.Sum(nil))
	if copyErr == nil && actual != expected {
		copyErr = errors.New("state member checksum mismatch")
	}
	return errors.Join(copyErr, output.Sync(), output.Close())
}
