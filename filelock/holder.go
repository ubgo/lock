package filelock

import (
	"context"
	"sync/atomic"
	"time"
)

// Holder represents an acquired lock. It is returned by Acquire and must
// be released via [Holder.Release] when the protected work is done.
//
// A Holder is single-use: once Release returns successfully (or with the
// error surfaced from os.Remove), subsequent calls are no-ops. Holders
// are safe for concurrent use, though there's rarely a reason to release
// from more than one goroutine.
type Holder struct {
	path       string
	owner      string    // random id written into the marker (owner=); Release checks it
	token      uint64    // fencing token assigned at Acquire (see Token method)
	name       string    // lock name; recorded for observability
	acquiredAt time.Time // wall-clock at Acquire; used for HoldDuration
	observe    observeOptions
	released   atomic.Bool
}

// Path returns the absolute path of the marker file backing this holder.
// Useful for logging and debugging — operators reading
// `cat <path>` will see the marker's identity and debug fields.
func (h *Holder) Path() string {
	return h.path
}

// Release removes the marker file, but only if it is still this
// Holder's marker. Calling Release more than once is a no-op — the
// second and subsequent calls return nil without touching the
// filesystem. This makes `defer holder.Release()` safe even when some
// earlier code path also released explicitly.
//
// The check and the delete run under the marker's guard (an advisory
// kernel lock on `<marker>.guard`, held for a few system calls), so a
// stale takeover cannot slip in between them. If the marker is gone or
// carries another holder's owner id — another process took it over as
// stale (a stale window shorter than this run), or Sweep or an
// operator removed it — Release leaves the file alone and returns
// [ErrLockLost]: the work done under this Holder may not have been
// exclusive the whole time.
//
// The wait for the guard is bounded (5s, the library-wide release
// timeout). Other errors indicate filesystem trouble (permission,
// read-only fs, an unreadable marker) that the caller probably wants
// to log; the marker is then left for the stale path or Sweep.
func (h *Holder) Release() error {
	if !h.released.CompareAndSwap(false, true) {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), releaseTimeout)
	err := removeOwnMarker(ctx, h.path, h.owner)
	cancel()

	// Observability: emit metrics + log even on error so operators
	// see the failure. Hold duration is from acquired-at to now.
	if !h.acquiredAt.IsZero() {
		h.observe.recordHold(h.name, nowFn().Sub(h.acquiredAt))
	}
	h.observe.recordActive(h.name, -1)
	return err
}
