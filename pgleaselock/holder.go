package pgleaselock

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"
)

// Holder is a taken lease. It holds no database connection: every
// method runs one short statement on the *sql.DB (or on the caller's
// transaction, for VerifyTx).
//
// A Holder is safe for concurrent use. Once Release returns, later
// Release calls are no-ops and Extend returns [ErrReleased].
type Holder struct {
	db         *sql.DB
	cfg        config
	table      string // quoted
	name       string // logical name (observability)
	key        string // row name: name, or name:slot in semaphore mode
	fence      uint64
	acquiredAt time.Time // wall clock, for HoldDuration

	mu        sync.Mutex
	expiresAt time.Time

	released   atomic.Bool
	releasedCh chan struct{}

	lost     chan struct{}
	lostOnce sync.Once
	errMu    sync.Mutex
	err      error

	renewCancel context.CancelFunc
	renewDone   chan struct{}
}

func newHolder(db *sql.DB, cfg config, table, name, key string, fence uint64, expiresAt time.Time) *Holder {
	return &Holder{
		db:         db,
		cfg:        cfg,
		table:      table,
		name:       name,
		key:        key,
		fence:      fence,
		acquiredAt: time.Now(),
		expiresAt:  expiresAt,
		releasedCh: make(chan struct{}),
		lost:       make(chan struct{}),
	}
}

// Name returns the lock name the Holder was acquired for.
func (h *Holder) Name() string { return h.name }

// Key returns the lease row's name: the lock name, or "<name>:<slot>"
// in semaphore mode. Pass it with [Holder.Token] to
// [Factory.VerifyTx] from code that only has these two values.
func (h *Holder) Key() string { return h.key }

// Token returns the fence: the row's counter after this taking. It
// rises by exactly one on every successful Acquire of the key and
// never goes back (Release keeps it), so it is strictly monotonic per
// key and never zero.
func (h *Holder) Token() uint64 { return h.fence }

// ExpiresAt returns the lease expiry as last written by Acquire or
// Extend, in the clock the lease uses (the database's by default).
func (h *Holder) ExpiresAt() time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.expiresAt
}

// Lost returns a channel that is closed when the Holder learns its
// lease is gone: an Extend (manual or auto-renew) or VerifyTx found
// [ErrLockLost] or [ErrLeaseExpired]. [Holder.Err] then says which.
// It is not closed by Release.
func (h *Holder) Lost() <-chan struct{} { return h.lost }

// Err returns the error that closed [Holder.Lost], or nil.
func (h *Holder) Err() error {
	h.errMu.Lock()
	defer h.errMu.Unlock()
	return h.err
}

func (h *Holder) markLost(err error) {
	if !errors.Is(err, ErrLockLost) && !errors.Is(err, ErrLeaseExpired) {
		return
	}
	h.lostOnce.Do(func() {
		h.errMu.Lock()
		h.err = err
		h.errMu.Unlock()
		close(h.lost)
	})
}

// Extend pushes the expiry to now + TTL while the lease is still ours
// and live. It returns [ErrLockLost] (as a *LeaseError) when someone
// else has taken the lease, [ErrLeaseExpired] when it lapsed first
// (an expired lease is not revived; acquire again), or [ErrReleased].
func (h *Holder) Extend(ctx context.Context) error {
	if h.released.Load() {
		return ErrReleased
	}
	return h.extend(ctx)
}

func (h *Holder) extend(ctx context.Context) error {
	var expiresAt time.Time
	err := h.db.QueryRowContext(ctx, fmt.Sprintf(extendSQL, h.table, clockExpr("$4")),
		h.key, int64(h.fence), h.cfg.ttl.Microseconds(), h.cfg.now()).Scan(&expiresAt) //nolint:gosec // fence fits bigint
	if err == nil {
		h.mu.Lock()
		h.expiresAt = expiresAt
		h.mu.Unlock()
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("pgleaselock: extend %q: %w", h.key, err)
	}
	s, rerr := readState(ctx, h.db, h.table, h.key, h.cfg)
	if rerr != nil {
		return rerr
	}
	lerr := classify(h.key, h.fence, s)
	if lerr == nil {
		// The row turned live between the two statements only if our
		// own expiry was exactly "now"; report it as expired.
		lerr = &LeaseError{Key: h.key, Fence: h.fence, CurrentFence: s.fence, Err: ErrLeaseExpired}
	}
	h.markLost(lerr)
	return lerr
}

// VerifyTx checks, inside the caller's transaction, that this Holder's
// fence is still the row's fence and the lease is live, and locks the
// lease row FOR SHARE until tx ends. While tx is open nobody can take
// the lease over, even once it has expired (Acquire returns
// [ErrLocked]), so writes made in tx after a nil VerifyTx commit only
// while the lease is ours.
//
// It returns [ErrLockLost] or [ErrLeaseExpired] (as a *LeaseError);
// the caller should roll back. VerifyTx works after Release too, and
// then reports ErrLeaseExpired.
//
// Keep such transactions short: while one is open, takeovers are
// refused and this Holder's own Extend and Release (on other
// connections) wait for it to end.
func (h *Holder) VerifyTx(ctx context.Context, tx *sql.Tx) error {
	err := verifyIn(ctx, tx, h.table, h.key, h.fence, h.cfg)
	h.markLost(err)
	return err
}

// Release ends the lease: expires_at is cleared, the row and its fence
// stay, and the next Acquire gets fence+1. Calling Release more than
// once is a no-op.
//
// It returns [ErrLockLost] when someone else had already taken the
// lease, or [ErrLeaseExpired] when it had lapsed before Release (the
// lease is cleared anyway): in both cases the work done under it may
// not have been exclusive the whole time.
//
// Release takes no context: it runs on its own background context
// bounded by 5s (the library-wide release rule, see the root
// package's ReleaseTimeout).
func (h *Holder) Release() error {
	return h.ReleaseContext(context.Background())
}

// ReleaseContext is Release with ctx bounding how long the caller
// waits. The statement runs on a context detached from ctx and bounded
// by 5s, so an ended ctx (a job that ran until its deadline) still
// ends the lease: when ctx is already done, ReleaseContext waits for
// the release and returns its result; when ctx ends while the release
// runs, it returns ctx.Err() and the release finishes in the
// background.
func (h *Holder) ReleaseContext(ctx context.Context) error {
	if !h.released.CompareAndSwap(false, true) {
		return nil
	}
	close(h.releasedCh)
	h.stopRenew()
	return runRelease(ctx, h.release)
}

func (h *Holder) release(ctx context.Context) error {
	var wasLive bool
	err := h.db.QueryRowContext(ctx, fmt.Sprintf(releaseSQL, h.table, clockExpr("$3")),
		h.key, int64(h.fence), h.cfg.now()).Scan(&wasLive) //nolint:gosec // fence fits bigint

	h.cfg.observe.recordHold(h.name, time.Since(h.acquiredAt))
	h.cfg.observe.recordActive(h.name, -1)

	switch {
	case errors.Is(err, sql.ErrNoRows):
		s, rerr := readState(ctx, h.db, h.table, h.key, h.cfg)
		if rerr != nil {
			return &LeaseError{Key: h.key, Fence: h.fence, Err: ErrLockLost}
		}
		lerr := classify(h.key, h.fence, s)
		if lerr == nil {
			lerr = &LeaseError{Key: h.key, Fence: h.fence, CurrentFence: s.fence, Err: ErrLockLost}
		}
		return lerr
	case err != nil:
		return fmt.Errorf("pgleaselock: release %q: %w", h.key, err)
	case !wasLive:
		return &LeaseError{Key: h.key, Fence: h.fence, CurrentFence: h.fence, Err: ErrLeaseExpired}
	}
	return nil
}

// startRenew launches the auto-renew loop when a renew interval is set.
func (h *Holder) startRenew() {
	if h.cfg.renewInterval <= 0 {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	h.renewCancel = cancel
	h.renewDone = make(chan struct{})
	go h.renewLoop(ctx)
}

func (h *Holder) stopRenew() {
	if h.renewCancel == nil {
		return
	}
	h.renewCancel()
	<-h.renewDone
}

func (h *Holder) renewLoop(ctx context.Context) {
	defer close(h.renewDone)
	t := time.NewTicker(h.cfg.renewInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		cctx, cancel := context.WithTimeout(ctx, h.cfg.ttl)
		err := h.extend(cctx)
		cancel()
		switch {
		case err == nil:
		case errors.Is(err, ErrLockLost), errors.Is(err, ErrLeaseExpired):
			h.cfg.observe.logRenewError(h.name, err)
			return
		case ctx.Err() != nil:
			return
		default:
			h.cfg.observe.logRenewError(h.name, err) // transient; retry next tick
		}
	}
}
