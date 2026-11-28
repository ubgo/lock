package lock

import (
	"context"
	"time"
)

// ReleaseTimeout is the bound every backend puts on a release.
//
// # The release rule
//
// Freeing a lock must not depend on a context the caller may already
// have cancelled: a job that ran until its deadline still has to give
// the lock back, or the name stays locked until its TTL (or for ever,
// for a session-held lock in a pooled connection). Every backend in
// this family therefore releases like this:
//
//   - Release() takes no context. It runs the release on its own
//     background context bounded by ReleaseTimeout.
//   - ReleaseContext(ctx), on the backends whose release does network
//     I/O (redislock, pglock, pgleaselock, etcdlock), runs the release
//     on a context detached from ctx (values kept, cancellation
//     dropped) and bounded by ReleaseTimeout. If ctx is already done
//     when it is called, it waits for that release and returns its
//     result. If ctx ends while the release is still running, it
//     stops waiting and returns ctx.Err(), and the release carries on
//     in the background until it finishes or ReleaseTimeout passes.
//   - The AsLocker adapters' Release() follows the first rule; the
//     adapters also have ReleaseContext, which follows the second
//     (see [ContextReleaser] and the [ReleaseContext] helper).
//   - WithLock releases with ReleaseContext(ctx), so a job that ended
//     because ctx ran out still frees the lock.
//
// A release that cannot reach the service within ReleaseTimeout fails
// with an error; the lock then ends the backend's own way (TTL, lease
// expiry, session end).
const ReleaseTimeout = 5 * time.Second

// ContextReleaser is implemented by holders whose release does I/O
// and accepts a context: every network backend's *Holder and its
// AsLocker adapter. The context bounds how long the caller waits, not
// whether the release is attempted (see [ReleaseTimeout]).
type ContextReleaser interface {
	ReleaseContext(ctx context.Context) error
}

// ReleaseContext releases h with ctx when h implements
// [ContextReleaser], and with h.Release() otherwise.
func ReleaseContext(ctx context.Context, h Holder) error {
	if cr, ok := h.(ContextReleaser); ok {
		return cr.ReleaseContext(ctx)
	}
	return h.Release()
}

// LossNotifier is implemented by holders that can learn, while held,
// that their lock is gone: pglock (the session's connection died),
// etcdlock (the lease's keepalive stopped), pgleaselock and redislock
// (an Extend, auto-renew or VerifyTx found the lease taken or
// expired). Their AsLocker adapters implement it too.
//
// Lost returns a channel that is closed once the holder knows the lock
// is lost; Err then returns the reason (the backend's ErrLockLost, or
// an error wrapping it). Lost is not closed by Release. A lost lock is
// a signal to stop work that needs exclusivity; it is not a release,
// so Release should still be called.
//
// filelock, flock and memlock have no way to lose a held lock without
// the holder releasing it (flock, memlock) or cannot notice it without
// polling the filesystem (filelock, whose Release reports it as
// ErrLockLost), and do not implement it.
type LossNotifier interface {
	Lost() <-chan struct{}
	Err() error
}

// Lost returns h's Lost channel when h implements [LossNotifier], and
// nil otherwise. A nil channel never becomes ready, so
//
//	select {
//	case <-lock.Lost(h):
//	    return lock.LostErr(h) // stop: the lock is gone
//	case <-work:
//	}
//
// works for every backend.
func Lost(h Holder) <-chan struct{} {
	if ln, ok := h.(LossNotifier); ok {
		return ln.Lost()
	}
	return nil
}

// LostErr returns h's Err() when h implements [LossNotifier], and nil
// otherwise.
func LostErr(h Holder) error {
	if ln, ok := h.(LossNotifier); ok {
		return ln.Err()
	}
	return nil
}
