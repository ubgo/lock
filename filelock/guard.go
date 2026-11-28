package filelock

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"
)

// releaseTimeout bounds how long Release waits for a marker's guard.
// It matches the library-wide release rule (github.com/ubgo/lock
// ReleaseTimeout): a release never waits without a bound.
const releaseTimeout = 5 * time.Second

// errGuardBusy is returned by tryLockFile when another open file holds
// the guard.
var errGuardBusy = errors.New("filelock: guard busy")

// guardPath returns the guard file for a marker or fence file. Guard
// files end in ".guard", so they never collide with a marker
// ("<name>.lock", "<name>.<slot>.lock") or a fence ("<name>.fence") of
// any lock name.
func guardPath(path string) string {
	return path + ".guard"
}

// withGuard runs fn while holding an exclusive kernel advisory lock
// (flock(2) on Unix, LockFileEx on Windows) on the guard file of path.
//
// Every step that changes or removes an existing marker (stale
// takeover, Release, Sweep) and every fence bump runs under the guard,
// so the read that decides ("is it stale?", "is it still mine?") and
// the rename or delete that acts on it cannot interleave with another
// process doing the same. Creating a marker where none exists needs no
// guard: it is an atomic exclusive create, and an existing marker only
// changes under the guard.
//
// The kernel drops the lock when the descriptor is closed or the
// process dies, so a crash inside fn never leaves the guard held. The
// guard file itself is never deleted: deleting it would let one
// process lock the old, unlinked file while another locks a new one at
// the same path.
//
// The wait for a busy guard is bounded by ctx. The guard is held only
// for a few system calls, so a wait normally lasts microseconds.
func withGuard(ctx context.Context, path string, fn func() error) error {
	f, err := os.OpenFile(guardPath(path), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return fmt.Errorf("filelock: open guard: %w", err)
	}
	defer func() { _ = f.Close() }() // closing drops the kernel lock

	backoff := 50 * time.Microsecond
	for {
		err := tryLockFile(f)
		if err == nil {
			break
		}
		if !errors.Is(err, errGuardBusy) {
			return fmt.Errorf("filelock: lock guard: %w", err)
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return fmt.Errorf("filelock: wait for guard: %w", ctx.Err())
		case <-timer.C:
		}
		if backoff < 5*time.Millisecond {
			backoff *= 2
		}
	}
	return fn()
}
