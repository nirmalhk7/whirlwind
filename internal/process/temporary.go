//go:build darwin || linux

package process

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Temporary records only directories allocated by the supervisor. The registry
// stays outside the sandbox, even when its entire scratch home is writable.
type Temporary struct {
	Path   string
	Device uint64
	Inode  uint64
	record string
}

type TemporaryReport struct {
	Bytes            int64  `json:"bytes"`
	ReclaimableBytes int64  `json:"reclaimable_bytes"`
	Failures         int    `json:"cleanup_failures"`
	LastCleanup      string `json:"last_cleanup,omitempty"`
}

var temporaryMu sync.Mutex

func NewTemporary(prefix string) (*Temporary, error) {
	return newTemporary(prefix, ".active")
}

// A detached sandbox can outlive its host process. Its lifecycle evidence
// remains protected until the caller has reconciled the external runtime.
func NewRecoveryTemporary(prefix string) (*Temporary, error) {
	return newTemporary(prefix, ".recovery")
}

func newTemporary(prefix, suffix string) (*Temporary, error) {
	base := os.TempDir()
	if prefix == "ww-run-" {
		base = "/private/tmp"
	}
	base, err := filepath.EvalSymlinks(base)
	if err != nil {
		return nil, err
	}
	path, err := os.MkdirTemp(base, prefix)
	if err != nil {
		return nil, err
	}
	d := &Temporary{Path: path}
	info, err := os.Lstat(path)
	if err == nil {
		stat := info.Sys().(*syscall.Stat_t)
		d.Device, d.Inode = uint64(stat.Dev), uint64(stat.Ino)
		if root := os.Getenv(registryEnvironment); root != "" {
			dir := filepath.Join(root, "temporary")
			d.record = filepath.Join(dir, filepath.Base(path)+suffix)
			err = d.register(dir)
		}
	}
	if err != nil {
		return nil, errors.Join(err, os.Remove(path))
	}
	return d, nil
}

func validateTemporaryRegistry(dir string) error {
	for _, path := range []string{filepath.Dir(dir), dir} {
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if !info.IsDir() || info.Mode().Perm()&0022 != 0 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
			return errors.New("unsafe temporary registry")
		}
	}
	return nil
}

func (d *Temporary) register(dir string) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	if err := validateTemporaryRegistry(dir); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".pending-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = errors.Join(json.NewEncoder(f).Encode(d), f.Sync(), f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), d.record)
}

func (d *Temporary) verify() error {
	info, err := os.Lstat(d.Path)
	if err != nil {
		return err
	}
	stat := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || stat.Uid != uint32(os.Geteuid()) || uint64(stat.Dev) != d.Device || uint64(stat.Ino) != d.Inode {
		return fmt.Errorf("temporary directory identity changed: %s", d.Path)
	}
	return nil
}

// Removal is authorized only after the owner has drained. A failed deletion
// becomes eligible for periodic retry, unlike an active process's directory.
func (d *Temporary) Remove() error {
	temporaryMu.Lock()
	defer temporaryMu.Unlock()
	return d.remove()
}

func (d *Temporary) remove() error {
	err := d.verify()
	var files, bytes int64
	if err == nil {
		files, bytes, _ = temporarySize(d.Path)
		err = os.RemoveAll(d.Path)
		if err == nil {
			if _, check := os.Lstat(d.Path); !os.IsNotExist(check) {
				err = fmt.Errorf("cannot verify removal of %s: %v", d.Path, check)
			}
		}
	} else if os.IsNotExist(err) {
		err = nil
	}
	if d.record != "" {
		if err == nil {
			if e := os.Remove(d.record); e != nil && !os.IsNotExist(e) {
				err = e
			}
		}
		if err != nil && !strings.HasSuffix(d.record, ".retry") {
			retry := strings.TrimSuffix(d.record, filepath.Ext(d.record)) + ".retry"
			if e := os.Rename(d.record, retry); e != nil {
				err = errors.Join(err, e)
			} else {
				d.record = retry
			}
		}
		if err == nil {
			if e := updateCleanupTime(filepath.Dir(d.record)); e != nil {
				log.Printf("record temporary cleanup: %v", e)
			}
		}
	}
	if err != nil {
		log.Printf("temporary cleanup failed for %s: %v", filepath.Base(d.Path), err)
		return errors.Join(ErrCleanup, err)
	}
	log.Printf("temporary cleanup %s files=%d logical_bytes=%d", filepath.Base(d.Path), files, bytes)
	return nil
}

func updateCleanupTime(dir string) error {
	f, err := os.CreateTemp(dir, ".time-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(dir, "last-cleanup"))
}

func temporarySize(path string) (int64, int64, error) {
	var files, bytes int64
	err := filepath.WalkDir(path, func(_ string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		info, err := entry.Info()
		if err == nil {
			files++
			bytes += info.Size()
		}
		return err
	})
	return files, bytes, err
}

func TemporaryStorage(root string) (TemporaryReport, error) {
	return scanTemporary(root, false, false)
}

func RetryTemporary(root string) {
	if _, err := scanTemporary(root, true, false); err != nil {
		log.Printf("retry temporary cleanup: %v", err)
	}
}

func RunTemporaryCleanup(ctx context.Context, root string) {
	ticker := time.NewTicker(30 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			RetryTemporary(root)
		}
	}
}

// Only startup, under the state lock after Reap, can reclaim .active records.
func scanTemporary(root string, clean, startup bool) (TemporaryReport, error) {
	temporaryMu.Lock()
	defer temporaryMu.Unlock()
	var report TemporaryReport
	dir := filepath.Join(root, "temporary")
	if err := validateTemporaryRegistry(dir); err != nil {
		if os.IsNotExist(err) {
			return report, nil
		}
		return report, err
	}
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return report, nil
	}
	if err != nil {
		return report, err
	}
	for _, entry := range entries {
		name := entry.Name()
		if name == "last-cleanup" {
			if info, err := entry.Info(); err == nil {
				report.LastCleanup = info.ModTime().UTC().Format(time.RFC3339Nano)
			}
			continue
		}
		retry := strings.HasSuffix(name, ".retry")
		switch filepath.Ext(name) {
		case ".retry":
		case ".active":
			if clean && !startup {
				continue
			}
		case ".recovery":
			if clean {
				continue
			}
		default:
			continue
		}
		d, err := readTemporary(dir, entry)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			report.Failures++
			log.Printf("skip temporary record %q: %v", name, err)
			continue
		}
		if clean {
			if d.remove() != nil {
				report.Failures++
			}
			continue
		}
		if retry {
			report.Failures++
		}
		if err = d.verify(); err != nil {
			if !retry && !os.IsNotExist(err) {
				report.Failures++
			}
			continue
		}
		_, size, err := temporarySize(d.Path)
		if err != nil && !retry && !os.IsNotExist(err) {
			report.Failures++
		}
		report.Bytes += size
		if retry {
			report.ReclaimableBytes += size
		}
	}
	return report, nil
}

func readTemporary(dir string, entry fs.DirEntry) (*Temporary, error) {
	if !entry.Type().IsRegular() {
		return nil, errors.New("invalid temporary record type")
	}
	var d Temporary
	d.record = filepath.Join(dir, entry.Name())
	raw, err := os.ReadFile(d.record)
	if err != nil {
		return nil, err
	}
	if err = json.Unmarshal(raw, &d); err != nil {
		return nil, err
	}
	name := filepath.Base(d.Path)
	base, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		return nil, err
	}
	if strings.HasPrefix(name, "ww-run-") {
		base = "/private/tmp"
	} else if !strings.HasPrefix(name, "whirlwind-") {
		return nil, errors.New("unexpected temporary name")
	}
	if d.Path != filepath.Join(base, name) || name+filepath.Ext(entry.Name()) != entry.Name() || d.Inode == 0 {
		return nil, errors.New("invalid temporary directory ownership")
	}
	return &d, nil
}
