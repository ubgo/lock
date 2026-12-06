// Package pgleaselock is a Postgres lease kept as a row: a named lock
// with an expiry time and a stored fencing token, on database/sql.
//
// Each lock name is one row in a table you create once with
// [Factory.Migrate], or with your application's one migrate.Auto call
// from github.com/ubgo/sqlb/contrib/migrate, passing [Contribution]:
//
//	name        text PRIMARY KEY
//	fence       bigint       -- +1 on every successful take, never goes back
//	owner       text         -- who took it (informational)
//	expires_at  timestamptz  -- NULL once released
//	acquired_at timestamptz
//	updated_at  timestamptz
//
// Acquire is one statement: insert the row, or take it over when the
// previous lease has expired or was released, raising the fence by one.
// Extend pushes expires_at forward while the fence is still ours.
// Release clears expires_at and keeps the row, so the fence survives
// and the next taker gets fence+1.
//
// # Why a row and not an advisory lock
//
// The sister module pglock uses pg_try_advisory_lock, which lives in a
// database session: the Holder keeps one pooled connection for as long
// as the lock is held, and its fencing token (txid_current()) is not
// stored anywhere another transaction could compare against.
// pgleaselock holds no connection between calls (every call is one
// short statement or transaction, so it works behind a pooler in
// transaction mode and across many transactions of a long job), and the
// fence lives in the row, so any transaction can check it:
//
//	tx, _ := db.BeginTx(ctx, nil)
//	if err := holder.VerifyTx(ctx, tx); err != nil {
//	    _ = tx.Rollback() // lease lost or expired: do not write
//	    return err
//	}
//	// ... writes ...
//	return tx.Commit() // commits only while the lease is still ours
//
// VerifyTx locks the lease row FOR SHARE for the rest of the caller's
// transaction, so no one can take the lease over until that
// transaction ends.
//
// # Choosing between pglock and pgleaselock
//
//	┌───────────────────────────┬──────────────────────┬─────────────────────────┐
//	│                           │ pglock               │ pgleaselock             │
//	├───────────────────────────┼──────────────────────┼─────────────────────────┤
//	│ Mechanism                 │ advisory lock        │ row with expiry + fence │
//	│ Driver                    │ pgx (*pgxpool.Pool)  │ database/sql (*sql.DB)  │
//	│ Connection held while     │ yes, one per lock    │ no                      │
//	│   locked                  │                      │                         │
//	│ Pooler in transaction mode│ no                   │ yes                     │
//	│ Crash recovery            │ instant (session end)│ after the TTL           │
//	│ TTL to size               │ none                 │ yes (+ Extend/renew)    │
//	│ Fence checkable in a tx   │ no (not stored)      │ yes (VerifyTx)          │
//	│ Setup                     │ none                 │ Migrate once            │
//	└───────────────────────────┴──────────────────────┴─────────────────────────┘
//
// # Clock
//
// Expiry is computed and compared with the database's clock
// (clock_timestamp()) by default: every client, on every host, reads
// one clock, so clock skew between application hosts cannot make two
// holders both believe they hold the lease. [WithClock] replaces it
// with a Go function for tests that need to move time; never mix
// clocks between processes that share a table.
//
// # Driver
//
// The module imports no driver. Pass any *sql.DB opened with a
// Postgres driver that understands $1 placeholders and timestamptz
// (pgx's stdlib adapter, lib/pq).
package pgleaselock

import (
	"errors"
	"fmt"
	"time"
)

// ErrLocked is returned by Acquire when another holder has a live
// lease on the name. Callers typically check it with [errors.Is] and
// skip their work.
var ErrLocked = errors.New("pgleaselock: already locked")

// ErrLockLost is returned when the lease row's fence is no longer the
// caller's: someone else took the lease after it expired (or the row
// is gone). Work done under the old fence must not be committed.
var ErrLockLost = errors.New("pgleaselock: lease lost to another holder")

// ErrLeaseExpired is returned when the fence is still the caller's but
// the lease is no longer live: it expired (and nobody has taken it
// yet) or it was released. Extend refuses to revive an expired lease;
// acquire again instead.
var ErrLeaseExpired = errors.New("pgleaselock: lease expired")

// ErrReleased is returned when a method is called on a Holder after
// Release.
var ErrReleased = errors.New("pgleaselock: holder already released")

// LeaseError carries the details behind [ErrLocked], [ErrLockLost]
// and [ErrLeaseExpired]. It unwraps to one of the three, so callers
// can use errors.Is for the kind and errors.As for the details.
//
// For ErrLocked (a refused Acquire or AcquireAll) it describes the
// lease that was in the way, read by the same statement that found it
// held: Key is the held row (for AcquireAll, the first held key in
// sorted order; in semaphore mode, slot 0), Fence is 0 (the caller has
// none yet), and CurrentFence, ExpiresAt and Owner are the holder's.
type LeaseError struct {
	// Key is the lease row's name.
	Key string
	// Fence is the fence the caller presented (0 for ErrLocked).
	Fence uint64
	// CurrentFence is the fence stored in the row (0 when no row was
	// visible, for example a first insert of the key still in flight).
	CurrentFence uint64
	// ExpiresAt is the row's expiry (zero when released or no row).
	ExpiresAt time.Time
	// Owner is the row's owner column (set for ErrLocked; empty when
	// the holder stored none).
	Owner string
	// Err is ErrLocked, ErrLockLost or ErrLeaseExpired.
	Err error
}

func (e *LeaseError) Error() string {
	if errors.Is(e.Err, ErrLocked) {
		msg := fmt.Sprintf("%v (key %q, current fence %d", e.Err, e.Key, e.CurrentFence)
		if !e.ExpiresAt.IsZero() {
			msg += ", expires " + e.ExpiresAt.UTC().Format(time.RFC3339Nano)
		}
		if e.Owner != "" {
			msg += fmt.Sprintf(", owner %q", e.Owner)
		}
		return msg + ")"
	}
	return fmt.Sprintf("%v (key %q, fence %d, current fence %d)", e.Err, e.Key, e.Fence, e.CurrentFence)
}

// Unwrap returns ErrLocked, ErrLockLost or ErrLeaseExpired.
func (e *LeaseError) Unwrap() error { return e.Err }
