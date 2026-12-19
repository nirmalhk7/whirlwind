package workflow

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"whirlwind/internal/model"
	"whirlwind/internal/store"
)

var errDispatchBlocked = errors.New("dispatch blocked")

type dispatchGuard struct {
	sync.Mutex
	low         bool
	retries     int
	next        time.Time
	recovery    error
	diskWarning string
	npmWarnings map[string]npmHold
}

func (s Settings) diskLimits() (int, int) {
	stop, resume := s.DiskStopGiB, s.DiskResumeGiB
	if stop == 0 {
		stop = 5
	}
	if resume == 0 {
		resume = 10
	}
	return stop, resume
}
func (s Settings) ValidateDiskLimits() error {
	stop, resume := s.diskLimits()
	if stop < 1 || resume <= stop {
		return errors.New("workers.disk_resume_gib must exceed positive disk_stop_gib")
	}
	return nil
}
func isDiskFull(err error) bool {
	return errors.Is(err, syscall.ENOSPC) || err != nil && (strings.Contains(err.Error(), "no space left on device") || strings.Contains(err.Error(), "database or disk is full"))
}

func DiskHeld(root string) (bool, error) {
	_, err := os.Lstat(filepath.Join(root, ".disk-pressure"))
	if os.IsNotExist(err) {
		return false, nil
	}
	return err == nil, err
}

func (s Settings) DiskHealth(low bool, paths ...string) (string, error) {
	stop, resume := s.diskLimits()
	var warning string
	for _, path := range paths {
		if path == "" {
			continue
		}
		var stat syscall.Statfs_t
		for {
			err := syscall.Statfs(path, &stat)
			if err == nil {
				break
			}
			if !os.IsNotExist(err) || filepath.Dir(path) == path {
				return "", fmt.Errorf("check free space at %s: %w", path, err)
			}
			path = filepath.Dir(path)
		}
		free := float64(stat.Bavail) * float64(stat.Bsize) / (1 << 30)
		if free <= float64(resume) {
			warning = fmt.Sprintf("%.2f GiB free at %s. Free space above %d GiB.", free, path, resume)
			if low || free < float64(stop) {
				return "", errors.New(warning)
			}
		}
	}
	return warning, nil
}

func (e *Engine) publishHealth(err error) {
	lines := []string{}
	for key, hold := range e.guard.npmWarnings {
		if time.Since(hold.retryAt) > time.Minute {
			delete(e.guard.npmWarnings, key)
			continue
		}
		lines = append(lines, hold.message)
	}
	slices.Sort(lines)
	state := model.DispatchHealth{Checked: true, BlockReason: dispatchRecoveryReason(err), Warning: strings.TrimSpace(e.guard.diskWarning + "\n" + strings.Join(slices.Compact(lines), "\n"))}
	var prev model.DispatchHealth
	if previous := e.dispatchHealth.Load(); previous != nil {
		prev = *previous
	}
	if prev == state {
		return
	}
	e.dispatchHealth.Store(&state)
	if (prev.BlockReason == "") != (state.BlockReason == "") || (prev.Warning == "") != (state.Warning == "") {
		log.Printf("dispatch health block=%q warning=%q", state.BlockReason, state.Warning)
	}
}

func (e *Engine) diskFailure(err error) {
	e.guard.Lock()
	defer e.guard.Unlock()
	wasLow := e.guard.low
	e.holdDisk()
	e.publishHealth(fmt.Errorf("storage full at %s, free space before retry: %w", e.Root, err))
	if !wasLow {
		e.Wake()
	}
}

// A zero-length marker keeps the hysteresis latch across supervisor restarts.
func (e *Engine) holdDisk() {
	if e.guard.low {
		return
	}
	e.guard.low = true
	f, err := os.OpenFile(filepath.Join(e.Root, ".disk-pressure"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err == nil {
		_ = f.Close()
	} else if !os.IsExist(err) {
		log.Printf("cannot persist disk hold: %v", err)
	}
}
func (e *Engine) checkDisk(ctx context.Context) error {
	ctx = store.WithoutSettingsSource(ctx)
	marker := filepath.Join(e.Root, ".disk-pressure")
	if !e.guard.low {
		if _, err := os.Lstat(marker); err == nil {
			e.guard.low = true
		} else if !os.IsNotExist(err) {
			return errors.Join(errDispatchBlocked, err)
		}
	}
	paths := []string{e.Root, filepath.Join(e.Root, "worktrees"), filepath.Join(e.Root, "verification")}
	rows, err := e.Store.List(ctx, "projects")
	if err != nil {
		return err
	}
	for _, row := range rows {
		p, err := store.Decode[model.Project](row)
		if err != nil {
			return err
		}
		if p.Policy.Quality != nil {
			paths = append(paths, p.Policy.Quality.Root)
		}
	}
	warning, err := e.settings(ctx).DiskHealth(e.guard.low, paths...)
	e.guard.diskWarning = warning
	if err != nil {
		e.holdDisk()
		e.publishHealth(err)
		return errors.Join(errDispatchBlocked, err)
	}
	if e.guard.low {
		if err := os.Remove(marker); err != nil && !os.IsNotExist(err) {
			e.publishHealth(err)
			return errors.Join(errDispatchBlocked, err)
		}
		e.guard.low = false
	}
	return nil
}
