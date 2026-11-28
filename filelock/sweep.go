package filelock

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Sweep walks the factory's directory and reclaims marker files that
// are stale according to the factory's default [StaleStrategy] /
// [WithStaleAfter] configuration. Returns the number of markers
// removed.
//
// Sweep is the cleanup mechanism for crashed or interrupted holders
// whose markers Acquire never had reason to inspect (Acquire only
// reclaims the slot it actively wants — see docs/design/races.md).
// In semaphore mode (n>1) markers can otherwise pile up indefinitely
// if a holder crashes and the next caller happens to find a different
// free slot.
//
// # When to run it
//
// Run Sweep periodically (a cron / [Factory.WithLock] sweep is fine).
// Recommended interval: half the shortest stale window you care
// about — e.g. if the tightest [WithStaleAfter] in your service is
// 10 minutes, sweep every 5.
//
// Wrap Sweep in its own filelock.WithLock with a name like
// "filelock-sweep" to avoid two sweepers stepping on each other:
//
//	locks := filelock.NewFactory(filelock.WithDir("/var/run"))
//	_ = locks.WithLock(ctx, "filelock-sweep", func(ctx context.Context) error {
//	    n, err := locks.Sweep(ctx)
//	    log.Info("filelock sweep", "reclaimed", n, "err", err)
//	    return nil
//	})
//
// # Race semantics
//
// Sweep reads, judges and removes each marker under the marker's
// guard (the same advisory kernel lock that stale takeover and
// Release take), so the marker it removes is exactly the one it found
// stale: a takeover cannot rename a fresh marker into place between
// the check and the remove (docs/design/races.md). Guard files
// (`*.guard`) and the fence sidecars are never removed.
//
// Sweep uses the factory's default config to evaluate staleness; per
// call-site overrides (different stale windows per lock name) are not
// reachable through Sweep. This is by design — debug fields written
// to markers are never trusted by readers (§4.5). If your service
// has wildly varying stale windows, set the factory default
// conservatively (long) so Sweep doesn't reclaim too aggressively;
// per-call sites with tighter windows still take over via Acquire.
//
// Errors from filesystem operations on individual markers are
// swallowed and the sweep continues — Sweep is best-effort cleanup,
// not a transaction. A directory-level error (cannot read the dir)
// is returned.
func (f *Factory) Sweep(ctx context.Context) (int, error) {
	cfg := f.defaults
	entries, err := os.ReadDir(cfg.dir)
	if err != nil {
		return 0, fmt.Errorf("filelock: sweep readdir: %w", err)
	}
	reclaimed := 0
	for _, entry := range entries {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return reclaimed, ctxErr
		}
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasSuffix(name, ".lock") {
			continue
		}
		path := filepath.Join(cfg.dir, name)
		if reclaimOne(ctx, path, cfg) {
			reclaimed++
		}
	}
	return reclaimed, nil
}

// reclaimOne reads, checks and (if stale) removes a single marker
// under its guard. Returns true iff the marker was removed.
func reclaimOne(ctx context.Context, path string, cfg config) bool {
	removed := false
	_ = withGuard(ctx, path, func() error {
		m, err := readMarker(path)
		if err != nil {
			// Vanished or unreadable — leave it (unreadable markers are
			// an operator concern; we don't want Sweep to mask
			// corruption by silently deleting them).
			return nil
		}
		if !isStale(m, cfg) {
			return nil
		}
		if err := os.Remove(path); err == nil {
			removed = true
		}
		return nil
	})
	return removed
}
