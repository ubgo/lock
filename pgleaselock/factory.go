package pgleaselock

import (
	"context"
	"database/sql"
	"time"

	"github.com/ubgo/sqlb/contrib/migrate"
)

// Factory holds the *sql.DB and shared options for many lock names.
// Per-call options on each method override the factory defaults.
type Factory struct {
	db       *sql.DB
	defaults config
}

// NewFactory returns a [Factory] backed by db, the application's own
// *sql.DB opened with any Postgres driver.
func NewFactory(db *sql.DB, opts ...Option) *Factory {
	return &Factory{db: db, defaults: applyOptions(defaultConfig(), opts)}
}

// Migrate brings the factory's lease table to this release's
// declaration. See the package-level [Migrate].
func (f *Factory) Migrate(ctx context.Context) error {
	return Migrate(ctx, f.db, WithTable(f.defaults.table))
}

// Contribution is the factory's lease table as a contrib/migrate
// contribution, for an application's one migrate.Auto call. See the
// package-level [Contribution].
func (f *Factory) Contribution() (migrate.Contribution, error) {
	return contribution(f.defaults)
}

// Acquire takes the lease for name. It returns [ErrLocked] when
// another holder's lease is live, or when a transaction has the lease
// row locked (a VerifyTx in progress), even if the lease has expired:
// a takeover never happens under an open fenced transaction.
//
// The refusal is a *LeaseError that unwraps to ErrLocked and carries
// the held key, its CurrentFence, ExpiresAt and Owner, read by the
// same statement that found the lease held. In semaphore mode it
// describes slot 0.
//
// Acquire does not wait for row locks (it uses FOR UPDATE SKIP
// LOCKED); the one wait left is on another transaction's in-flight
// first insert of the same new key.
func (f *Factory) Acquire(ctx context.Context, name string, opts ...Option) (*Holder, error) {
	return acquire(ctx, f.db, name, applyOptions(f.defaults, opts))
}

// AcquireAll takes the leases for every name in one transaction, all
// or nothing. Names are de-duplicated and taken in sorted order, so
// two callers asking for overlapping sets in any order cannot
// deadlock. If any name has a live lease, nothing is taken, no fence
// moves, and the error is a *LeaseError that unwraps to [ErrLocked]
// and describes the first held key in sorted order (its CurrentFence,
// ExpiresAt and Owner), read inside the same transaction.
//
// Semaphore mode ([WithMaxConcurrent] > 1) is not supported here.
func (f *Factory) AcquireAll(ctx context.Context, names []string, opts ...Option) (*Group, error) {
	return acquireAll(ctx, f.db, names, applyOptions(f.defaults, opts))
}

// WithLock acquires the lease for name, runs fn, releases. fn's error
// is returned; the release error only when fn returned nil.
func (f *Factory) WithLock(ctx context.Context, name string, fn func(context.Context) error, opts ...Option) (err error) {
	h, err := f.Acquire(ctx, name, opts...)
	if err != nil {
		return err
	}
	defer func() {
		if relErr := h.ReleaseContext(ctx); err == nil {
			err = relErr
		}
	}()
	return fn(ctx)
}

// VerifyTx is [Holder.VerifyTx] for code that has only the lease key
// and fence (for example, handed to another process with the work):
// inside tx it checks that fence is the row's current fence and the
// lease is live, and locks the row FOR SHARE until tx ends. It returns
// [ErrLockLost] or [ErrLeaseExpired] as a *LeaseError.
func (f *Factory) VerifyTx(ctx context.Context, tx *sql.Tx, key string, fence uint64, opts ...Option) error {
	cfg := applyOptions(f.defaults, opts)
	table, err := quoteTable(cfg.table)
	if err != nil {
		return err
	}
	return verifyIn(ctx, tx, table, key, fence, cfg)
}

// Lease is a snapshot of one lease row, for operators and tests.
type Lease struct {
	// Key is the row name.
	Key string
	// Exists is false when the key has never been acquired.
	Exists bool
	// Fence is the current fence (0 when the row does not exist).
	Fence uint64
	// Owner is the owner column as written by the last Acquire.
	Owner string
	// Held is true when the lease is live at the time of reading.
	Held bool
	// ExpiresAt is the expiry (zero once released).
	ExpiresAt time.Time
	// AcquiredAt is when the current fence was taken.
	AcquiredAt time.Time
}

// Inspect reads the lease row for key without locking it.
func (f *Factory) Inspect(ctx context.Context, key string, opts ...Option) (Lease, error) {
	cfg := applyOptions(f.defaults, opts)
	table, err := quoteTable(cfg.table)
	if err != nil {
		return Lease{}, err
	}
	s, err := readState(ctx, f.db, table, key, cfg)
	if err != nil {
		return Lease{}, err
	}
	return Lease{
		Key:        key,
		Exists:     s.exists,
		Fence:      s.fence,
		Owner:      s.owner,
		Held:       s.live(),
		ExpiresAt:  s.expiresAt.Time,
		AcquiredAt: s.acquiredAt.Time,
	}, nil
}
