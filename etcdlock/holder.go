package etcdlock

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"go.etcd.io/etcd/api/v3/v3rpc/rpctypes"
	clientv3 "go.etcd.io/etcd/client/v3"
	"go.etcd.io/etcd/client/v3/concurrency"
)

// Holder represents an acquired etcd-backed lock. Owns an etcd
// session (lease) and a concurrency.Mutex; Release tears both down.
type Holder struct {
	session    *concurrency.Session
	mutex      *concurrency.Mutex
	token      uint64
	name       string    // recorded for observability
	acquiredAt time.Time // wall-clock at Acquire; used for HoldDuration
	observe    observeOptions
	released   atomic.Bool

	lost      chan struct{}
	lostOnce  sync.Once
	errMu     sync.Mutex
	err       error
	stopWatch chan struct{} // closed by Release before it ends the session
	watchDone chan struct{}
}

func newHolder(session *concurrency.Session, mutex *concurrency.Mutex, token uint64) *Holder {
	h := &Holder{
		session:   session,
		mutex:     mutex,
		token:     token,
		lost:      make(chan struct{}),
		stopWatch: make(chan struct{}),
		watchDone: make(chan struct{}),
	}
	go h.watch()
	return h
}

// Token returns the etcd revision at which this holder won the lock
// (the create revision of its key). etcd revisions are globally
// monotonic across the entire etcd cluster, so it's a stronger
// fencing token than per-name counters.
func (h *Holder) Token() uint64 {
	return h.token
}

// Key returns the etcd key actually written for this holder. Useful
// for `etcdctl get <key>` debugging.
func (h *Holder) Key() string {
	return h.mutex.Key()
}

// LeaseID returns the etcd lease the lock key is attached to
// (`etcdctl lease timetolive <id>`).
func (h *Holder) LeaseID() clientv3.LeaseID {
	return h.session.Lease()
}

// Lost returns a channel that is closed when the Holder's etcd session
// ends while the lock is held: the lease expired (the keepalive could
// not reach etcd for longer than the TTL), was revoked, or the client
// was closed. etcd deletes the lock key with the lease, so another
// caller may hold the lock from then on. [Holder.Err] says why. Lost
// is not closed by Release. It satisfies
// github.com/ubgo/lock.LossNotifier.
//
// A revoked or expired lease is noticed at the next keepalive
// response (the client sends one every TTL/3). During a partition the
// notice comes when the client gives up on the
// lease (about one TTL after the last successful keepalive); etcd may
// already have expired the lease a little earlier by its own clock.
// Keep using the fencing token where you write.
func (h *Holder) Lost() <-chan struct{} { return h.lost }

// Err returns the error that closed [Holder.Lost] (wrapping
// [ErrLockLost]), or nil.
func (h *Holder) Err() error {
	h.errMu.Lock()
	defer h.errMu.Unlock()
	return h.err
}

func (h *Holder) markLost(err error) {
	h.lostOnce.Do(func() {
		h.errMu.Lock()
		h.err = err
		h.errMu.Unlock()
		close(h.lost)
	})
}

// watch waits for the session to end. Release closes stopWatch before
// it ends the session, so an end caused by Release is not a loss.
func (h *Holder) watch() {
	defer close(h.watchDone)
	select {
	case <-h.stopWatch:
		return
	case <-h.session.Done():
	}
	select {
	case <-h.stopWatch:
		return
	default:
	}
	h.markLost(fmt.Errorf("%w: lease %x ended", ErrLockLost, int64(h.session.Lease())))
}

// Release unlocks via the concurrency.Mutex (which deletes the
// holder's key) and revokes the session's lease. Calling Release more
// than once is a no-op.
//
// Release takes no context: it runs on its own background context
// bounded by 5s (the library-wide release rule, see the root
// package's ReleaseTimeout). It returns an error wrapping
// [ErrLockLost] when the session had already ended (see
// [Holder.Lost]).
func (h *Holder) Release() error {
	return h.ReleaseContext(context.Background())
}

// ReleaseContext is Release with ctx bounding how long the caller
// waits. The unlock and the lease revoke run on a context detached
// from ctx and bounded by 5s, so an ended ctx (a job that ran until
// its deadline) still frees the lock: when ctx is already done,
// ReleaseContext waits for the release and returns its result; when
// ctx ends while it runs, it returns ctx.Err() and the release
// finishes in the background.
func (h *Holder) ReleaseContext(ctx context.Context) error {
	if !h.released.CompareAndSwap(false, true) {
		return nil
	}
	close(h.stopWatch)
	<-h.watchDone
	return runRelease(ctx, h.release)
}

func (h *Holder) release(ctx context.Context) error {
	lostErr := h.Err()
	unlockErr := h.mutex.Unlock(ctx)
	// Stop the keepalive and revoke the lease with our bounded context
	// (Session.Close would revoke on the session's own context, bounded
	// only by the TTL). Revoking deletes every key on the lease, the
	// lock key included, so a revoke that succeeds frees the lock even
	// if the unlock above failed.
	h.session.Orphan()
	_, revokeErr := h.session.Client().Revoke(ctx, h.session.Lease())

	if !h.acquiredAt.IsZero() {
		h.observe.recordHold(h.name, time.Since(h.acquiredAt))
	}
	h.observe.recordActive(h.name, -1)

	switch {
	case lostErr != nil:
		return lostErr
	case errors.Is(revokeErr, rpctypes.ErrLeaseNotFound):
		// The lease had already expired: the key went with it.
		lerr := fmt.Errorf("%w: lease %x had expired", ErrLockLost, int64(h.session.Lease()))
		h.markLost(lerr)
		return lerr
	case revokeErr == nil:
		return nil
	case unlockErr != nil:
		return fmt.Errorf("etcdlock: unlock: %w (revoke: %v)", unlockErr, revokeErr)
	default:
		return fmt.Errorf("etcdlock: revoke lease: %w", revokeErr)
	}
}
