package filelock

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Lock is a single-name marker-file lock. Construct one via [New]; the
// value is immutable so the same Lock can be safely shared across
// goroutines. For services with many lock names that share configuration
// (a common dir, a common stale window, etc.), prefer [Factory] — Lock
// is the standalone form for one-off cases.
type Lock struct {
	name string
	cfg  config
}

// New returns a [Lock] for the given name. The name is used as the
// marker filename: `<name>.lock`. Directory defaults to [os.TempDir];
// override with [WithDir].
func New(name string, opts ...Option) *Lock {
	return &Lock{
		name: name,
		cfg:  applyOptions(defaultConfig(), opts),
	}
}

// Name returns the lock name as supplied to [New].
func (l *Lock) Name() string {
	return l.name
}

// Path returns the absolute path of the marker file the lock will
// create on Acquire. The directory portion can be overridden per-call
// via Acquire(ctx, WithDir(...)) — Path reflects the lock's static
// configuration, not any per-call override.
func (l *Lock) Path() string {
	return markerPath(l.cfg.dir, l.name)
}

// Acquire creates the marker file. Returns a [Holder] on success;
// returns [ErrLocked] if another live holder already holds it; any
// other error indicates a filesystem problem.
//
// If the existing marker represents a crashed or otherwise-dead holder,
// Acquire takes it over per the configured [StaleStrategy] (default
// [StaleStrategyPIDFirst]). See docs/design/crash-recovery.md for the algorithm.
//
// ctx is honoured at entry — a cancelled context returns ctx.Err()
// without touching the filesystem. There is no Wait variant; Acquire
// either succeeds, takes over a stale lock, or returns ErrLocked.
//
// Per-call opts override the Lock's construction-time configuration
// for this Acquire only; the Lock itself is unchanged.
func (l *Lock) Acquire(ctx context.Context, opts ...Option) (*Holder, error) {
	cfg := applyOptions(l.cfg, opts)
	return acquire(ctx, l.name, cfg)
}

// markerPath returns the marker file path for a given dir+name. Kept
// in one place so the layout convention (<dir>/<name>.lock) lives next
// to the code that reads and writes it. Singleton mode (the default
// and the only mode prior to M5) keeps the v0.1 layout.
func markerPath(dir, name string) string {
	return filepath.Join(dir, name+".lock")
}

// slotMarkerPath returns the per-slot marker file path used in
// semaphore mode (n>1). The format is `<dir>/<name>.<slot>.lock` —
// flat (no nested directory) because os.MkdirAll on the lock dir is
// already idempotent and adding a per-name subdir buys nothing.
func slotMarkerPath(dir, name string, slot int) string {
	return filepath.Join(dir, fmt.Sprintf("%s.%d.lock", name, slot))
}

// acquire is the internal worker shared by Lock.Acquire and
// Factory.Acquire.
//
// Algorithm (docs/design/crash-recovery.md):
//
//  1. Try atomic O_CREATE|O_EXCL. If it succeeds, write the marker
//     body and return — fresh acquire.
//  2. If the marker exists, read it and decide via the strategy
//     whether the existing holder is alive (ErrLocked) or stale
//     (take it over via temp-file + rename).
//
// In semaphore mode (cfg.maxConcurrent > 1) the algorithm runs against
// each slot in order until one succeeds; if every slot returns
// ErrLocked the function returns ErrLocked. Other errors short-circuit
// (we don't keep trying slots after a filesystem error).
//
// Observability — if any of [WithMetrics] / [WithSpanStarter] /
// [WithLogger] / [WithTraceIDExtractor] is configured, this function
// emits the corresponding events.
func acquire(ctx context.Context, name string, cfg config) (h *Holder, err error) {
	start := time.Now()
	cfg.traceID = cfg.observe.extractTraceID(ctx)

	ctx, finishSpan := cfg.observe.startSpan(ctx, "filelock.Acquire")
	defer func() {
		finishSpan(err)
		outcome := outcomeFor(err)
		cfg.observe.recordAcquire(name, outcome, time.Since(start), err)
		if outcome == OutcomeAcquired {
			cfg.observe.recordActive(name, +1)
			if h != nil {
				h.observe = cfg.observe
				h.name = name
				h.acquiredAt = nowFn()
			}
		}
	}()

	if err = ctx.Err(); err != nil {
		return nil, err
	}
	if err = os.MkdirAll(cfg.dir, 0o755); err != nil {
		return nil, fmt.Errorf("filelock: mkdir: %w", err)
	}

	if cfg.maxConcurrent <= 1 {
		h, err = acquireSlot(ctx, name, cfg, -1)
		return h, err
	}
	for slot := 0; slot < cfg.maxConcurrent; slot++ {
		h, err = acquireSlot(ctx, name, cfg, slot)
		if err == nil {
			return h, nil
		}
		if errors.Is(err, ErrLocked) {
			continue
		}
		return nil, err
	}
	return nil, ErrLocked
}

// outcomeFor maps an Acquire error into the stable Outcome string used
// by metrics labels and log fields.
func outcomeFor(err error) string {
	switch {
	case err == nil:
		return OutcomeAcquired
	case errors.Is(err, ErrLocked):
		return OutcomeErrLocked
	default:
		return OutcomeError
	}
}

// acquireSlot runs the §4.8 algorithm against a single slot. Pass
// slot=-1 for singleton mode (uses the v0.1 layout); slot>=0 selects
// `<dir>/<name>.<slot>.lock`.
//
// On success the holder's fencing token is bumped via the per-name
// sidecar (see fence.go). If the bump fails the marker is removed
// again and the error returned: a Holder never has token 0.
func acquireSlot(ctx context.Context, name string, cfg config, slot int) (*Holder, error) {
	slotCfg := cfg
	if slot >= 0 {
		slotCfg.slot = slot
		slotCfg.slotIsSet = true
	}

	var path string
	if slot < 0 {
		path = markerPath(cfg.dir, name)
	} else {
		path = slotMarkerPath(cfg.dir, name, slot)
	}

	h, err := acquireMarker(ctx, path, slotCfg)
	if err != nil {
		return nil, err
	}
	token, err := bumpFence(ctx, cfg.dir, name)
	if err != nil {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseTimeout)
		_ = removeOwnMarker(cleanupCtx, h.path, h.owner)
		cancel()
		return nil, err
	}
	h.token = token
	return h, nil
}

// acquireMarker is the marker-creation half of acquireSlot.
//
// The fast path creates the marker atomically and exclusively (see
// createMarker) and needs no guard. When a marker exists, everything
// else (read it, judge it, replace it) happens under the marker's
// guard (guard.go). An existing marker changes only under that guard,
// so the marker judged stale is exactly the one replaced, and of many
// callers that find the same stale marker at once exactly one takes it
// over: the others, once they get the guard, read the winner's fresh
// marker and return ErrLocked.
func acquireMarker(ctx context.Context, path string, cfg config) (*Holder, error) {
	// Step 1: fast path — create the marker exclusively.
	if h, err := createMarker(path, cfg); err == nil {
		return h, nil
	} else if !errors.Is(err, os.ErrExist) {
		return nil, err
	}

	// Step 2: marker exists. Decide stale vs held under the guard.
	var h *Holder
	err := withGuard(ctx, path, func() error {
		existing, readErr := readMarker(path)
		if readErr != nil {
			if errors.Is(readErr, os.ErrNotExist) {
				// Released between our create and the read: try once
				// more, the most contended caller wins.
				var err error
				h, err = createMarker(path, cfg)
				if errors.Is(err, os.ErrExist) {
					return ErrLocked
				}
				return err
			}
			// Unreadable (corrupt, permission). Don't take over
			// silently — surface the error so an operator sees it.
			return fmt.Errorf("filelock: read marker: %w", readErr)
		}
		if !isStale(existing, cfg) {
			return ErrLocked
		}
		var err error
		h, err = takeoverMarker(path, cfg)
		return err
	})
	if err != nil {
		return nil, err
	}
	return h, nil
}

// writeTempMarker writes a complete marker for cfg into a new temp
// file in dir (same filesystem, so link and rename stay atomic) and
// returns the temp path and the marker's owner id.
func writeTempMarker(dir string, cfg config) (string, string, error) {
	m, err := buildMarker(cfg)
	if err != nil {
		return "", "", err
	}
	tmp, err := os.CreateTemp(dir, ".filelock-new-*")
	if err != nil {
		return "", "", fmt.Errorf("filelock: marker tempfile: %w", err)
	}
	tmpPath := tmp.Name()
	if writeErr := writeMarker(tmp, m); writeErr != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return "", "", fmt.Errorf("filelock: write marker: %w", writeErr)
	}
	if closeErr := tmp.Close(); closeErr != nil {
		_ = os.Remove(tmpPath)
		return "", "", fmt.Errorf("filelock: close marker: %w", closeErr)
	}
	return tmpPath, m.owner, nil
}

// createMarker creates the marker at path only if none exists. It
// writes the full marker to a temp file first and hard-links it into
// place: link(2) fails with EEXIST when the path exists, so the create
// is exclusive, and the marker appears with its whole content (a
// reader never sees an empty or half-written marker). Returns
// os.ErrExist (wrapped) when a marker exists.
//
// Filesystems without hard links (FAT, some FUSE and network mounts)
// fall back to O_CREATE|O_EXCL plus a write; there a reader can see
// the marker before its content.
func createMarker(path string, cfg config) (*Holder, error) {
	tmpPath, owner, err := writeTempMarker(filepath.Dir(path), cfg)
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.Remove(tmpPath) }()

	linkErr := os.Link(tmpPath, path)
	switch {
	case linkErr == nil:
		return &Holder{path: path, owner: owner}, nil
	case errors.Is(linkErr, os.ErrExist):
		return nil, linkErr
	}

	// No hard links here: exclusive create, then copy the content.
	data, err := os.ReadFile(tmpPath)
	if err != nil {
		return nil, fmt.Errorf("filelock: read marker tempfile: %w", err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	if _, writeErr := f.Write(data); writeErr != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return nil, fmt.Errorf("filelock: write marker: %w", writeErr)
	}
	if closeErr := f.Close(); closeErr != nil {
		_ = os.Remove(path)
		return nil, fmt.Errorf("filelock: close: %w", closeErr)
	}
	return &Holder{path: path, owner: owner}, nil
}

// takeoverMarker replaces an existing marker. The caller holds the
// marker's guard. The temp file is created in the same directory so
// os.Rename is a same-filesystem, atomic replace (MoveFileEx with
// replace-existing on Windows).
func takeoverMarker(path string, cfg config) (*Holder, error) {
	tmpPath, owner, err := writeTempMarker(filepath.Dir(path), cfg)
	if err != nil {
		return nil, err
	}
	if renameErr := os.Rename(tmpPath, path); renameErr != nil {
		_ = os.Remove(tmpPath)
		return nil, fmt.Errorf("filelock: rename takeover marker: %w", renameErr)
	}
	return &Holder{path: path, owner: owner}, nil
}

// removeOwnMarker deletes the marker at path only if it is still the
// one written by the acquire with the given owner id. It runs under
// the marker's guard, so no takeover can replace the marker between
// the ownership check and the delete. It returns [ErrLockLost] when the
// marker is gone or belongs to someone else (it was taken over as
// stale, or removed by Sweep or an operator); the file is then left
// alone.
func removeOwnMarker(ctx context.Context, path, owner string) error {
	return withGuard(ctx, path, func() error {
		m, err := readMarker(path)
		switch {
		case errors.Is(err, os.ErrNotExist):
			return ErrLockLost
		case err != nil:
			return fmt.Errorf("filelock: read marker on release: %w", err)
		case m.owner != owner:
			return ErrLockLost
		}
		if err := os.Remove(path); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return ErrLockLost
			}
			return fmt.Errorf("filelock: remove: %w", err)
		}
		return nil
	})
}
