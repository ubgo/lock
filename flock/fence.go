package flock

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// fencePath returns the sidecar file path for a given dir+name.
// Singleton and semaphore modes share the same fence path: the
// fence counter is per-name, not per-slot, so a single monotonic
// sequence covers all holders of that lock name.
func fencePath(dir, name string) string {
	return filepath.Join(dir, name+".fence")
}

// fenceGuardPath returns the guard file serialising bumps of one
// fence. It ends in ".guard", so it never collides with a lock file
// ("<name>.lock", "<name>.<slot>.lock") or fence of any lock name.
func fenceGuardPath(fence string) string {
	return fence + ".guard"
}

// bumpFence reads the current fence value, increments it, writes the
// new value via temp-file + rename and returns it. The whole
// read-increment-write runs while holding an exclusive advisory lock
// on `<name>.fence.guard`, so concurrent slot holders (semaphore mode)
// and other processes never read the same value: every token is
// unique and greater than every earlier one. The guard file is never
// deleted (deleting a lock file in use breaks it, see Release).
//
// A missing sidecar starts at 0 (the first token is 1); an unreadable
// or corrupt one is an error, never a silent reset to 1.
func bumpFence(ctx context.Context, dir, name string) (uint64, error) {
	path := fencePath(dir, name)
	g, err := os.OpenFile(fenceGuardPath(path), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return 0, fmt.Errorf("flock: open fence guard: %w", err)
	}
	defer func() { _ = g.Close() }() // closing drops the kernel lock

	backoff := 50 * time.Microsecond
	for {
		err := tryLock(g)
		if err == nil {
			break
		}
		if !errors.Is(err, ErrLocked) {
			return 0, fmt.Errorf("flock: lock fence guard: %w", err)
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return 0, fmt.Errorf("flock: wait for fence guard: %w", ctx.Err())
		case <-timer.C:
		}
		if backoff < 5*time.Millisecond {
			backoff *= 2
		}
	}

	prev, err := readFence(path)
	if err != nil {
		return 0, err
	}
	if prev == math.MaxUint64 {
		return 0, fmt.Errorf("flock: fence %s is at its maximum", path)
	}
	next := prev + 1
	if err := writeFence(path, next); err != nil {
		return 0, err
	}
	return next, nil
}

// readFence reads the decimal uint64 from path. A missing file is 0;
// any other read error or malformed content is an error.
func readFence(path string) (uint64, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("flock: read fence: %w", err)
	}
	s := strings.TrimSpace(string(data))
	v, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("flock: fence %s is corrupt (%q): %w", path, s, err)
	}
	return v, nil
}

// writeFence atomically replaces path with v. Uses temp file +
// rename so a partial write never produces a half-readable fence
// file — readFence either sees the old value or the new one,
// never garbage. The caller holds the fence guard.
func writeFence(path string, v uint64) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".flock-fence-*")
	if err != nil {
		return fmt.Errorf("flock: fence tmp: %w", err)
	}
	tmpPath := tmp.Name()
	if _, err := fmt.Fprintf(tmp, "%d\n", v); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("flock: fence write: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("flock: fence close: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("flock: fence rename: %w", err)
	}
	return nil
}
