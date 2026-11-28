package filelock

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Token returns the monotonic fencing token assigned to this Holder at
// Acquire time. Pass it to downstream services to reject writes from
// stale lock holders — the canonical defense against the "process
// paused (GC, swap, ctrl-Z) then resumed and wrote with stale data"
// scenario described by Kleppmann's "How to do distributed locking".
//
// # Single-host scope
//
// In ubgo/filelock, fences are stored as a sidecar file
// `<dir>/<name>.fence` and incremented once per Acquire. The
// read-increment-write runs under the sidecar's guard (an advisory
// kernel lock on `<name>.fence.guard`), so every Acquire of a name,
// in singleton and semaphore mode alike, gets a token strictly greater
// than every token handed out before it, and no two holders share one.
//
// A token is never zero: if the sidecar cannot be read, parsed or
// written, Acquire removes its marker again and returns the error.
// A corrupt sidecar is reported, not silently reset to 1 (a reset
// would hand out tokens a downstream consumer has already seen).
//
// The counter lives in the page cache like any file write: it
// survives process crashes; after a host power loss it can be older
// than the last token handed out (the sidecar is not fsynced on every
// Acquire). Every holder of that host is gone at that point, but a
// downstream that persisted a higher token rejects the next ones
// until the counter passes it.
//
// # The same API across the family
//
// The same Token method is exposed by every backend in the ubgo/lock-*
// family. Distributed backends use their store's native primitive:
// etcd's revision, Postgres' txid_current() or a stored fence row,
// a Redis counter. Caller code is identical regardless of backend.
func (h *Holder) Token() uint64 {
	return h.token
}

// fencePath returns the sidecar file path for a given dir+name.
// Singleton and semaphore mode share the same fence path: the fence
// counter is per-name, not per-slot, so a single monotonic sequence
// covers all holders of that lock name.
func fencePath(dir, name string) string {
	return filepath.Join(dir, name+".fence")
}

// bumpFence reads the current fence value from disk, increments it,
// writes the new value via temp-file + rename, and returns the new
// value. All of it runs under the sidecar's guard, so concurrent
// Acquires (other slots, other processes) never read the same value.
// A missing sidecar starts at 0 (the first token is 1); an unreadable
// or corrupt one is an error.
func bumpFence(ctx context.Context, dir, name string) (uint64, error) {
	path := fencePath(dir, name)
	var next uint64
	err := withGuard(ctx, path, func() error {
		prev, err := readFence(path)
		if err != nil {
			return err
		}
		if prev == math.MaxUint64 {
			return fmt.Errorf("filelock: fence %s is at its maximum", path)
		}
		next = prev + 1
		return writeFence(path, next)
	})
	if err != nil {
		return 0, err
	}
	return next, nil
}

// readFence reads the decimal uint64 from path. A missing file is 0
// (first acquire); any other read error or malformed content is an
// error, so a damaged counter is never reset to 0 silently.
func readFence(path string) (uint64, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("filelock: read fence: %w", err)
	}
	s := strings.TrimSpace(string(data))
	v, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("filelock: fence %s is corrupt (%q): %w", path, s, err)
	}
	return v, nil
}

// writeFence atomically replaces path with v. Uses temp file + rename
// so a partial write never produces a half-readable fence file —
// readFence either sees the old value or the new one, never garbage.
// The caller holds the sidecar's guard.
func writeFence(path string, v uint64) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".filelock-fence-*")
	if err != nil {
		return fmt.Errorf("filelock: fence tmp: %w", err)
	}
	tmpPath := tmp.Name()
	if _, err := fmt.Fprintf(tmp, "%d\n", v); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("filelock: fence write: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("filelock: fence close: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("filelock: fence rename: %w", err)
	}
	return nil
}
