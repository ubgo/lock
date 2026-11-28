# pglock

> Postgres-backed distributed advisory lock. Session-tied —
> the kernel-equivalent crash safety, distributed across any process
> that can reach a shared Postgres.

```bash
go get github.com/ubgo/lock/pglock
```

Part of the [`ubgo/lock` family](#sister-modules).

## Quick start

```go
import (
    "context"
    "errors"

    "github.com/jackc/pgx/v5/pgxpool"
    "github.com/ubgo/lock/pglock"
)

func main() {
    pool, err := pgxpool.New(context.Background(), os.Getenv("DATABASE_URL"))
    if err != nil { panic(err) }
    defer pool.Close()

    locks := pglock.NewFactory(pool)

    err = locks.WithLock(ctx, "nightly-import", func(ctx context.Context) error {
        return runImport(ctx)
    })
    if errors.Is(err, pglock.ErrLocked) {
        // another process holds it; skip
        return
    }
}
```

## How it works

`pg_try_advisory_lock(key bigint)` is Postgres' built-in non-blocking
advisory lock. Every successful Acquire:

1. Pulls a dedicated connection out of the pool.
2. Runs `SELECT pg_try_advisory_lock($1)`.
3. Holds the connection for the lifetime of the lock.
4. On Release, runs `pg_advisory_unlock($1)` and returns the
   connection.

The lock is recorded against the **session** (i.e. the connection),
so when the connection drops — whether from a clean Release, a
Postgres restart, or the process crashing without saying goodbye —
Postgres releases the lock automatically. That's the killer feature:
distributed crash safety with no TTL to tune, no Sweep to run, no
PID probe.

## How does pglock compare?

| | This module | redislock | flock | filelock |
|---|---|---|---|---|
| Multi-host | ✅ | ✅ | ❌ | ❌ |
| Crash safety | Session close | TTL expiry | Kernel fd close | PID probe + Sweep |
| Need extra infra | Postgres | Redis | none | none |
| TTL to tune | none | yes | none | optional |
| Reentrant | ❌ (each Acquire uses its own session) | ❌ | ❌ | ❌ |
| Strong consistency | ✅ (single primary) | weakly | n/a | n/a |

**Pick `pglock` when** you already run Postgres and want distributed
locking with the simplest possible failure model. The session-close
guarantee makes the operational story very short: nothing to clean
up, nothing to size, nothing to monitor.

## Not reentrant

Postgres advisory locks are reentrant within one session, but pglock never reuses a session for a second lock: every `Acquire` takes its own connection from the pool and a Holder keeps its connection checked out. A second `Acquire` of a held name, from the same process too, runs on another session and returns `ErrLocked`, like every other backend in the family (see [`docs/non-goals.md`](../docs/non-goals.md) for why the family is non-reentrant).

## Fencing token

`Holder.Token()` is `txid_current()` read on the holder's session right after the lock is taken. Transaction ids rise across the whole Postgres instance, so later acquires get larger tokens, but the token is stored nowhere: no other transaction can ask whether it is still current. It is never 0: if that query fails, Acquire unlocks and returns the error. Use [`pgleaselock`](../pgleaselock) when the fence must be checked where you write.

## Releasing

`Release` / `ReleaseContext(ctx)` runs `pg_advisory_unlock` and returns the connection to the pool. `Release()` runs on its own background context bounded by 5s (`lock.ReleaseTimeout`, the library-wide release rule). `ReleaseContext(ctx)` (and `WithLock`, which releases with the ctx it was given) runs the release on a context detached from ctx and bounded the same way, so an ended ctx — a job that ran until its deadline — still frees the lock; ctx only bounds how long the caller waits (if it ends mid-release, the call returns `ctx.Err()` and the release finishes in the background). The `AsLocker` adapter's `Release()` follows the same rule and also exposes `ReleaseContext`, `Lost` and `Err`, so `lock.ReleaseContext(ctx, h)` and `lock.Lost(h)` work through `lock.Locker`. If the statement still fails, the connection is closed instead, which ends the session and drops the lock, and the error is returned.

## Lost sessions

While the lock is held, the Holder pings its connection every `WithHealthCheck` interval (default 10s; `0` turns it off). If the session dies (network drop, server restart, `pg_terminate_backend`, a ping that fails or times out), Postgres has dropped the lock: the Holder closes `Holder.Lost()` and `Holder.Err()` wraps `pglock.ErrLockLost`. `Release` then returns `ErrLockLost`, as it does when `pg_advisory_unlock` reports the lock was not held. A silently dropped TCP connection is noticed when a ping times out (the interval, at most 5s).

## API at a glance

| Symbol | Purpose |
|---|---|
| `New(pool, name, opts...) *Lock` | Construct a single-name lock. |
| `NewFactory(pool, opts...) *Factory` | Multi-name factory. |
| `Lock.Acquire(ctx, opts...) (*Holder, error)` | Take the lock. |
| `Factory.Acquire(ctx, name, opts...) (*Holder, error)` | Same, factory-scoped. |
| `Factory.WithLock(ctx, name, fn, opts...) error` | Acquire → fn → Release. |
| `WithLock(ctx, fl, fn, opts...) error` | Standalone form. |
| `Factory.AsLocker() lock.Locker` / `Lock.AsLocker()` | Backend-agnostic (maps `ErrLocked` to `lock.ErrLocked`). |
| `Holder.Release() error` / `Holder.ReleaseContext(ctx) error` | Idempotent. Postgres also releases on session close. |
| `Holder.Key() int64` | Internal pg_advisory key (for `pg_locks` queries); in semaphore mode the slot's key. |
| `Holder.Token() uint64` | `txid_current()` at Acquire; not stored; never 0. |
| `Holder.Lost() <-chan struct{}` / `Holder.Err() error` | Closed when the session dies while held (`lock.LossNotifier`). |
| `WithHealthCheck(d)` | How often a Holder pings its session. Default 10s; `0` off. |
| `Lock.Key() int64` | The name's base key (slot 0). |
| `WithKeyOffset(off)` | Namespace pglock's keyspace. Default 0. |
| `WithMaxConcurrent(n)` | Semaphore mode: up to `n` holders on keys `k+0 … k+n-1`. Default 1. Every caller of a name must pass the same `n`. |
| `WithLogger`, `WithMetrics`, `WithSpanStarter`, `WithTraceIDExtractor` | Observability hooks; a trace ID sets the session's `application_name` to `lock:<name>\|trace:<id>`. |
| `ErrLocked` | `pglock.ErrLocked` (not `lock.ErrLocked`; the `AsLocker` adapter translates). |

## Examples

### Cron-singleton across N replicas of a service

```go
locks := pglock.NewFactory(pool)

// Each replica calls this. Only one wins; others skip.
err := locks.WithLock(ctx, "midnight-billing", processBilling)
if errors.Is(err, pglock.ErrLocked) {
    log.Info("already in progress on another replica")
    return nil
}
return err
```

### Inspecting a held lock

The Postgres `pg_locks` view tells you who's holding what:

```sql
-- pg_locks splits a bigint advisory key into classid (high 32 bits)
-- and objid (low 32 bits), with objsubid = 1.
SELECT pid, granted
FROM pg_locks
WHERE locktype = 'advisory' AND objsubid = 1
  AND ((classid::bigint << 32) | objid::bigint) = $1; -- holder.Key()
```

This is great for "is the cron actually running, or did somebody
forget to release?" debugging — no marker file to read, just SQL.

### Namespacing keyspace

If your app already uses `pg_advisory_lock` for other purposes, use
`WithKeyOffset` to keep pglock's keys distinct:

```go
// Reserve the upper 4 bits of the key space for ubgo/pglock.
const pglockKeyspace = 0x1000_0000_0000_0000
locks := pglock.NewFactory(pool, pglock.WithKeyOffset(pglockKeyspace))
```

### Backend-agnostic — accept `lock.Locker`

```go
import "github.com/ubgo/lock"

type Service struct {
    locks lock.Locker
}

// Wire pglock for prod:
//   svc := &Service{locks: pglock.NewFactory(pool).AsLocker()}
//
// Wire memlock for tests:
//   svc := &Service{locks: memlock.NewFactory().AsLocker()}
```

## Testing your code that uses pglock

Tests in this repo gate on `PGLOCK_TEST_DSN`:

```bash
PGLOCK_TEST_DSN="postgres://user:pass@localhost/db?sslmode=disable" go test ./...
```

The CI workflow (run on demand) runs the test suite against a postgres:16 service container.

## Sister modules

| Module | When to pick |
|---|---|
| **`ubgo/lock/pglock`** *(this)* | Multi-host. Already running Postgres. |
| `ubgo/lock/pgleaselock` | Multi-host. Postgres lease row: holds no connection, stored fence checkable in your transaction. |
| `ubgo/lock/redislock` | Multi-host. AP semantics OK. |
| `ubgo/lock/etcdlock` | Multi-host. Strongest consistency. |
| `ubgo/lock/flock` | Single-host. Kernel-fenced. |
| `ubgo/lock/filelock` | Single-host. Operator-readable marker. |
| `ubgo/lock` | Shared interface. Backend-agnostic code. |

## License

Apache-2.0 — see [`LICENSE`](LICENSE).
