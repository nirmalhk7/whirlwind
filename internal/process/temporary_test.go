package process

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"
)

func TestTemporaryRetryProtectsConcurrentAndForeignFiles(t *testing.T) {
	root := t.TempDir()
	t.Setenv(registryEnvironment, root)
	t.Setenv("TMPDIR", t.TempDir())
	active, err := NewTemporary("whirlwind-status-")
	if err != nil {
		t.Fatal(err)
	}
	defer active.Remove()
	failed, err := NewTemporary("whirlwind-status-")
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(active.Path, "keep")
	if err = os.WriteFile(file, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(active.Path, filepath.Join(failed.Path, "link")); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(failed.Path, "cache"), []byte("cache"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(failed.Path, 0500); err != nil {
		t.Fatal(err)
	}
	if err = failed.Remove(); !errors.Is(err, ErrCleanup) {
		t.Fatalf("cleanup failure lost: %v", err)
	}
	if err = os.Chmod(failed.Path, 0700); err != nil {
		t.Fatal(err)
	}
	stats, err := TemporaryStorage(root)
	if err != nil || stats.Failures != 1 || stats.ReclaimableBytes < 5 || stats.Bytes < 9 {
		t.Fatalf("before retry: %+v %v", stats, err)
	}
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go RunTemporaryCleanup(ctx, root)
		synctest.Wait()
		time.Sleep(29 * time.Minute)
		if _, err := os.Stat(failed.Path); err != nil {
			t.Fatalf("retried early: %v", err)
		}
		time.Sleep(time.Minute)
		synctest.Wait()
	})
	if _, err = os.Stat(failed.Path); !os.IsNotExist(err) {
		t.Fatalf("cache survived retry: %v", err)
	}
	if _, err = os.Stat(file); err != nil {
		t.Fatal(err)
	}
	stats, err = TemporaryStorage(root)
	if err != nil || stats.Failures != 0 || stats.LastCleanup == "" {
		t.Fatalf("after retry: %+v %v", stats, err)
	}
}

func TestTemporaryStartupReclaimsOnlyOwnedDirectory(t *testing.T) {
	root := t.TempDir()
	t.Setenv(registryEnvironment, root)
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	foreign, err := os.MkdirTemp(tmp, "whirlwind-status-")
	if err != nil {
		t.Fatal(err)
	}
	dir, err := NewTemporary("whirlwind-status-")
	if err != nil {
		t.Fatal(err)
	}
	if err = Reap(root); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(dir.Path); !os.IsNotExist(err) {
		t.Fatal("orphan survived restart")
	}
	if _, err = os.Stat(foreign); err != nil {
		t.Fatal(err)
	}
}

func TestTemporaryRecoveryRejectsReplacedDirectory(t *testing.T) {
	root := t.TempDir()
	t.Setenv(registryEnvironment, root)
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	d, err := NewTemporary("whirlwind-status-")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(d.Path, d.Path+".old"); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(tmp, d.Path); err != nil {
		t.Fatal(err)
	}
	if err = Reap(root); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Readlink(d.Path); err != nil {
		t.Fatal(err)
	}
	stats, err := TemporaryStorage(root)
	if err != nil || stats.Failures != 1 || stats.ReclaimableBytes != 0 {
		t.Fatalf("replacement counted as disposable: %+v %v", stats, err)
	}
}

func TestTemporaryCleanupPreservesRegistrySymlinkTarget(t *testing.T) {
	root := t.TempDir()
	t.Setenv(registryEnvironment, root)
	t.Setenv("TMPDIR", t.TempDir())
	d, err := NewTemporary("whirlwind-status-")
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "keep")
	if err = os.WriteFile(target, []byte("untouched"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(target, filepath.Join(root, "temporary", "last-cleanup")); err != nil {
		t.Fatal(err)
	}
	if err = d.Remove(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(target)
	if err != nil || string(data) != "untouched" {
		t.Fatalf("followed symlink: %s %v", data, err)
	}
}

func TestStartupRetainsUnreconciledVerificationEvidence(t *testing.T) {
	root := t.TempDir()
	t.Setenv(registryEnvironment, root)
	t.Setenv("TMPDIR", t.TempDir())
	dir, err := NewRecoveryTemporary("whirlwind-check-runtime-")
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir.Path, "executions", "test", "openshell.json")
	if err = os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(file, []byte("recovery"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = Reap(root); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(file); err != nil {
		t.Fatal(err)
	}
}
