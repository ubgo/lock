// Package filelock is a marker-file based mutex for cooperating processes
// on the same filesystem.
//
// It is *advisory*: every participant must agree to call Acquire before
// touching the protected resource. There is no kernel-enforced fencing —
// for that, reach for [github.com/ubgo/lock/flock] or syscall.Flock
// directly.
//
// The lock works by creating a sentinel file exclusively (written in
// full to a temp file, then hard-linked into place; link(2) fails when
// the file exists). If the file already exists and its holder is alive
// Acquire returns [ErrLocked]. Release deletes the file if it is still
// its own (each marker carries a random owner id).
//
// Replacing a stale marker, releasing, sweeping and bumping the
// fencing counter run under a guard: an advisory kernel lock
// (flock(2) / LockFileEx) on a `.guard` file next to the marker, held
// for a few system calls and dropped by the kernel if the process
// dies. So exactly one of many callers takes over a stale marker, a
// Holder whose marker was taken over never deletes the new holder's
// marker, and fencing tokens are unique in semaphore mode too.
//
// The guarantees need a local filesystem with atomic link, rename and
// exclusive create, and advisory locks that every participant sees.
// Network filesystems do not reliably give all three (see
// docs/design/races.md). If you need to lock across machines, use a
// real distributed lock — Redis, etcd, or your database — not this.
//
// # Two ways to use it
//
// For one-off locks (CLI tools, tests) use [New] directly:
//
//	fl := filelock.New("oneoff", filelock.WithDir("/tmp"))
//	holder, err := fl.Acquire(ctx)
//	if errors.Is(err, filelock.ErrLocked) { return }
//	defer holder.Release()
//
// For services that lock many different names with shared config (the
// "28 cron singletons sharing one TempDir" case) use a [Factory]:
//
//	locks := filelock.NewFactory(filelock.WithDir(cfg.TempDir))
//	err := locks.WithLock(ctx, "syncjob", syncFn)
//
// # Interface compatibility
//
// Both [Lock] and [Factory] expose AsLocker which returns the shared
// [github.com/ubgo/lock.Locker] interface. Use it when you want to
// swap backends (filelock, flock, redislock, etc.) without changing
// caller code. If you only ever use filelock, ignore the interface
// and call methods on the concrete types directly — the package is
// usable standalone.
package filelock

import "errors"

// ErrLocked is returned by Acquire / WithLock when the lock is held by
// another live process. Callers typically check this with [errors.Is]
// and skip the work, rather than treating it as a hard error.
var ErrLocked = errors.New("filelock: already locked")

// ErrLockLost is returned by [Holder.Release] when the marker on disk
// is no longer this Holder's: another process took it over as stale
// (the stale window was shorter than this run), or Sweep or an
// operator removed it. Release then leaves the file alone. The work
// done under the Holder may not have been exclusive the whole time.
var ErrLockLost = errors.New("filelock: lock lost (marker taken over or removed)")
