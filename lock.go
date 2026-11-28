// Package lock is the shared interface for the ubgo/lock family — a
// suite of named-mutex implementations spanning single-host
// (filelock, flock), distributed (redislock, pglock, pgleaselock,
// etcdlock) and in-memory test (memlock) backends.
//
// Each concrete backend lives at its own subpath under
// github.com/ubgo/lock/<name>, and ships a typed Factory with the
// rich API for the mechanism it implements. This root package defines
// a tiny minimum-common-denominator interface so consumers who want
// polymorphism can take "any lock" — same shape as `database/sql`'s
// driver interface.
//
// # Direct backend use (the dominant case)
//
//	import "github.com/ubgo/lock/filelock"
//	locks := filelock.NewFactory(filelock.WithDir("/tmp"))
//	err := locks.WithLock(ctx, "job", fn, filelock.WithStaleAfter(5*time.Minute))
//
// # Polymorphic use (library authors)
//
//	import "github.com/ubgo/lock"
//
//	type TaskRunner struct {
//	    locks lock.Locker
//	}
//
//	func (r *TaskRunner) Run(ctx context.Context, name string, fn func() error) error {
//	    h, err := r.locks.Acquire(ctx, name)
//	    if errors.Is(err, lock.ErrLocked) {
//	        return nil // already running; skip
//	    }
//	    if err != nil {
//	        return err
//	    }
//	    defer h.Release()
//	    return fn()
//	}
//
// Wiring is at startup — your consumers decide which backend goes
// behind the [Locker] interface.
//
// # Releasing and losing a lock
//
// Every backend follows one release rule, documented on
// [ReleaseTimeout]: a release never depends on a context the caller
// may already have cancelled. Two optional interfaces carry what some
// backends add: [ContextReleaser] (ReleaseContext(ctx)) and
// [LossNotifier] (Lost() / Err()), with the helpers [ReleaseContext],
// [Lost] and [LostErr] that work on any Holder.
//
// The interface deliberately stays minimal — `Acquire(ctx, name)`
// returning a `Holder` with `Release()`. Anything richer (options,
// fencing tokens, auto-renewal, max-concurrent, sweep) lives on the
// concrete backend's typed surface where callers can use it without
// abstraction loss.
package lock

import (
	"context"
	"errors"
)

// Locker takes a named lock. Implementations live under
// github.com/ubgo/lock/<backend> — and any user-defined type that
// satisfies the contract.
type Locker interface {
	// Acquire takes the named lock. Returns a Holder on success or an
	// error otherwise. Implementations return ErrLocked (this package's
	// sentinel) when the lock is currently held by someone else.
	//
	// The context bounds how long Acquire may block on backend I/O —
	// for backends that don't block (marker file, flock, in-memory) the
	// context is honored only for cancellation.
	Acquire(ctx context.Context, name string) (Holder, error)
}

// Holder is the typed handle returned by a successful Acquire. The
// minimal contract is Release; concrete implementations return a
// richer type (e.g. *filelock.Holder with Token() and Path()) that
// satisfies this interface.
type Holder interface {
	// Release frees the lock. Idempotent — calling Release more than
	// once on the same Holder returns nil after the first call.
	//
	// Release takes no context and never depends on one: backends that
	// do I/O to release run it on their own background context bounded
	// by [ReleaseTimeout] (the release rule). Holders that also accept
	// a context implement [ContextReleaser]; holders that can notice a
	// lost lock while held implement [LossNotifier].
	Release() error
}

// ErrLocked is the canonical sentinel returned when a lock is held
// by someone else. Every backend's AsLocker adapter translates its own
// sentinel into this exact value (compare via errors.Is), so
// polymorphic consumers branch without per-backend type switches.
// The concrete Factory / Lock methods of each backend return that
// backend's own ErrLocked instead (filelock.ErrLocked,
// redislock.ErrLocked, …; pgleaselock wraps its sentinel in a
// *LeaseError), which does not match lock.ErrLocked:
//
//	h, err := locks.Acquire(ctx, "job")
//	if errors.Is(err, lock.ErrLocked) {
//	    // someone else has it — skip this run
//	}
var ErrLocked = errors.New("lock: locked")
