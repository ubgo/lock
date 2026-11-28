package pglock

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Holder represents an acquired Postgres advisory lock. It owns a
// dedicated connection pulled from the pool — that connection's
// session holds the lock until Release returns the connection (and
// runs pg_advisory_unlock), or the connection's underlying socket
// dies.
//
// A Holder is single-use: once Release returns, subsequent calls are
// no-ops.
type Holder struct {
	conn       *pgxpool.Conn
	key        int64
	token      uint64    // txid_current() captured at Acquire (see Token)
	name       string    // recorded for observability
	acquiredAt time.Time // wall-clock at Acquire; used for HoldDuration
	observe    observeOptions
	released   atomic.Bool

	lost     chan struct{}
	lostOnce sync.Once
	errMu    sync.Mutex
	err      error

	stopWatch chan struct{} // closed by Release to stop the health check
	watchDone chan struct{} // closed when the health check has returned; nil if none
}

// Lost returns a channel that is closed when the Holder learns that
// its session is gone: the connection holding the lock was closed or
// failed its periodic ping (see [WithHealthCheck]), or Release found
// the lock no longer held. Postgres drops a session's advisory locks
// when the session ends, so another caller may hold the lock from then
// on. [Holder.Err] says why. Lost is not closed by Release. It
// satisfies github.com/ubgo/lock.LossNotifier.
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

// startWatch launches the health check when an interval is set.
func (h *Holder) startWatch(interval time.Duration) {
	h.stopWatch = make(chan struct{})
	if interval <= 0 {
		return
	}
	h.watchDone = make(chan struct{})
	go h.watch(interval)
}

// watch pings the held connection every interval. A ping runs on its
// own bounded context, not on one Release cancels: cancelling a pgx
// query closes the connection, which would drop the lock under a
// Holder that is about to release it normally. Release waits for a
// ping in flight instead.
func (h *Holder) watch(interval time.Duration) {
	defer close(h.watchDone)
	timeout := interval
	if timeout > releaseTimeout {
		timeout = releaseTimeout
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-h.stopWatch:
			return
		case <-t.C:
		}
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		err := h.conn.Ping(ctx)
		cancel()
		if err == nil {
			continue
		}
		select {
		case <-h.stopWatch:
			return
		default:
		}
		h.markLost(fmt.Errorf("%w: health check: %w", ErrLockLost, err))
		// The session is gone or unusable; make sure it is ended so
		// nobody keeps using a connection whose lock is not held.
		closeCtx, cancelClose := context.WithTimeout(context.Background(), releaseTimeout)
		_ = h.conn.Conn().Close(closeCtx)
		cancelClose()
		return
	}
}

func (h *Holder) stopWatching() {
	close(h.stopWatch)
	if h.watchDone != nil {
		<-h.watchDone
	}
}

// Key returns the bigint key Postgres sees for this lock. pg_locks
// splits a bigint advisory key into classid (high 32 bits) and objid
// (low 32 bits) with objsubid = 1, so find the holder with
//
//	SELECT pid FROM pg_locks
//	WHERE locktype = 'advisory' AND objsubid = 1
//	  AND ((classid::bigint << 32) | objid::bigint) = <key>
func (h *Holder) Key() int64 {
	return h.key
}

// Token returns the Postgres transaction ID captured at the time
// of Acquire — `txid_current()`. Postgres txids are monotonic per
// instance; use as a fencing token to defend against stale-holder
// writes downstream. It is never zero: if the txid query fails,
// Acquire unlocks and returns the error.
func (h *Holder) Token() uint64 {
	return h.token
}

// Release runs pg_advisory_unlock on the held connection and returns
// the connection to the pool. Calling Release more than once is a
// no-op.
//
// Release takes no context: it runs on its own background context
// bounded by 5s (the library-wide release rule, see the root
// package's ReleaseTimeout).
//
// If the process crashes without calling Release, Postgres releases
// the advisory lock automatically when it notices the session has
// disconnected — the killer feature of pglock.
func (h *Holder) Release() error {
	return h.ReleaseContext(context.Background())
}

// ReleaseContext is Release with ctx bounding how long the caller
// waits. The unlock runs on a context detached from ctx and bounded by
// 5s, so an ended ctx (a job that ran until its deadline) still
// unlocks: when ctx is already done, ReleaseContext waits for the
// unlock and returns its result; when ctx ends while it runs, it
// returns ctx.Err() and the release finishes in the background.
//
// If the unlock statement fails (a network error, the 5s bound), the
// connection is closed instead of being returned to the pool: closing
// ends the session, and Postgres drops every advisory lock the session
// held. Returning it to the pool would leave the lock held for as long
// as that pooled connection lives. The error is still returned. If
// the unlock reports the lock was not held (the session lost it), the
// error wraps [ErrLockLost].
func (h *Holder) ReleaseContext(ctx context.Context) error {
	if !h.released.CompareAndSwap(false, true) {
		return nil
	}
	return runRelease(ctx, h.release)
}

func (h *Holder) release(ctx context.Context) error {
	h.stopWatching()

	var ok bool
	err := h.conn.QueryRow(ctx, "SELECT pg_advisory_unlock($1)", h.key).Scan(&ok)
	if err != nil {
		closeCtx, cancel := context.WithTimeout(context.Background(), releaseTimeout)
		_ = h.conn.Conn().Close(closeCtx)
		cancel()
	}
	h.conn.Release()

	if !h.acquiredAt.IsZero() {
		h.observe.recordHold(h.name, time.Since(h.acquiredAt))
	}
	h.observe.recordActive(h.name, -1)

	switch {
	case err != nil && h.Err() != nil:
		// The health check had already found the session gone.
		return h.Err()
	case err != nil:
		return fmt.Errorf("pglock: advisory_unlock: %w", err)
	case !ok:
		lerr := fmt.Errorf("%w: pg_advisory_unlock(%d) found it not held", ErrLockLost, h.key)
		h.markLost(lerr)
		return lerr
	}
	return nil
}
