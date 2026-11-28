# pglock — guide

> Postgres-backed distributed advisory lock. Session-tied — the
> kernel-equivalent crash safety, distributed across any process
> that can reach a shared Postgres.

## When to use pglock

**Pick pglock when:**

- Multiple hosts need to coordinate.
- You **already run Postgres** for your application data.
- You want the simplest crash-recovery story in the family —
  Postgres releases the lock when the session disconnects, with
  no TTL to size, no Sweep to run, no PID probe.
- Strong-consistency single-primary semantics are enough (you're
  not running multi-primary Postgres).

**Don't pick pglock when:**

- You don't already run Postgres — adding it just for locking is
  rarely justified.
- You need a **fencing token another transaction can check**: pglock's
  token is `txid_current()` taken at Acquire and stored nowhere. Use
  [`pgleaselock`](./pgleaselock.md).
- The lock must **outlive a connection** (a job across many
  transactions, a pooler in transaction mode) or your app is on
  `database/sql`: pglock holds a pgx connection per lock. Use
  [`pgleaselock`](./pgleaselock.md).
- You need lockless multi-region distribution — Postgres is
  primary-bottlenecked.

## Quickstart

```go
import (
    "context"
    "errors"

    "github.com/jackc/pgx/v5/pgxpool"
    "github.com/ubgo/lock/pglock"
)

func nightlyImport(ctx context.Context, pool *pgxpool.Pool) error {
    locks := pglock.NewFactory(pool)

    err := locks.WithLock(ctx, "nightly-import", func(ctx context.Context) error {
        return runImport(ctx)
    })
    if errors.Is(err, pglock.ErrLocked) {
        return nil // another process holds it; skip
    }
    return err
}
```

## How it works

`pg_try_advisory_lock(key bigint)` is Postgres' native non-blocking
advisory lock. Every successful Acquire:

1. **Pulls a dedicated connection out of the pool** (`pool.Acquire(ctx)`).
2. Runs `SELECT pg_try_advisory_lock($1)` on that connection.
3. **Holds the connection** for the lifetime of the lock.
4. While held, pings that connection every `WithHealthCheck` interval (default 10s) so `Holder.Lost()` closes if the session dies.
5. On Release, runs `pg_advisory_unlock($1)` and returns the connection to the pool.

The lock is recorded against the **session** (i.e. the
connection). When the connection drops — clean Release, process
crash, network drop, server restart — Postgres releases the
advisory lock automatically.

**That's the killer feature**: distributed crash safety with no
TTL to tune, no Sweep, no PID probe.

### String name → int64 key

`pg_advisory_lock` takes a bigint. Arbitrary string names are
hashed via FNV-1a into an int64 — collision-proof at any
realistic lock-name count (~1.8e19 keyspace).

### Not reentrant

Postgres advisory locks are reentrant within one session, but every Acquire takes its own connection from the pool and a held Holder keeps its connection checked out. A second Acquire of a held name — from the same process, Lock or Factory — runs on a different session and returns `ErrLocked`, like every other backend.

### Semaphore mode

`WithMaxConcurrent(n)` lets up to `n` holders hold a name at once. Slot `i` is the advisory lock on key `k+i`, where `k` is the name's key (FNV-1a plus `WithKeyOffset`); Acquire tries the slots in order and takes the first free one, each on its own connection. Every caller of a name must pass the same `n` (it is not stored), and the `n` consecutive keys can in theory collide with another name's key or with other `pg_advisory_lock` users — namespace with `WithKeyOffset`.

### Fencing token

`Token()` is `txid_current()` read on the holder's session right after the lock is taken: it rises across the whole instance, so a later acquire gets a larger token, but it is stored nowhere, so no other transaction can check it. It is never 0: if the query fails, Acquire unlocks and returns the error.

### Releasing and lost sessions

`Release()` runs `pg_advisory_unlock` on its own background context bounded by 5s (`lock.ReleaseTimeout`). `ReleaseContext(ctx)` runs it on a context detached from ctx and bounded the same way, so an ended ctx (as with `WithLock` after the work hit its deadline) still unlocks; ctx only bounds how long the caller waits. If the statement still fails, the connection is closed rather than returned to the pool: closing ends the session and drops the lock. The error is still returned.

If the session dies while you hold the lock (connection closed, server restart, `pg_terminate_backend`, a ping that fails or times out), Postgres drops the lock and the Holder notices at its next health-check ping: `Holder.Lost()` closes and `Holder.Err()` wraps `pglock.ErrLockLost`. `Release` then returns `ErrLockLost`, as it does when `pg_advisory_unlock` reports the lock was not held. A ping detects a silently dropped TCP connection only when it times out (the interval, at most 5s). `WithHealthCheck(0)` turns the check off.

## API reference

```go
// Construction
fl := pglock.New(pool, "name")
locks := pglock.NewFactory(pool)

// Acquire
holder, err := fl.Acquire(ctx)
holder, err := locks.Acquire(ctx, "name")
defer holder.Release()

// WithLock
err := locks.WithLock(ctx, "name", func(ctx context.Context) error {
    return doWork(ctx)
})

// Holder methods
holder.Release()                // Idempotent; own 5s-bounded context
holder.ReleaseContext(ctx)      // ctx bounds the wait; an ended ctx still unlocks
<-holder.Lost()                 // closed if the session dies while held; holder.Err() says why
holder.Key() int64              // Postgres key held (the slot's key in semaphore mode)
holder.Token() uint64           // txid_current() at Acquire; not stored

// Backend-agnostic (ErrLocked becomes lock.ErrLocked)
var l lock.Locker = locks.AsLocker()
```

### Options

| Option | Default | Purpose |
|---|---|---|
| `WithKeyOffset(off int64)` | 0 | Add an offset to every name's hashed key. Use to namespace pglock from other `pg_advisory_lock` users in the same database. |
| `WithMaxConcurrent(n int)` | 1 | Semaphore mode: up to `n` holders, keys `k+0 … k+n-1`. |
| `WithHealthCheck(d time.Duration)` | 10s | How often a Holder pings its session so `Lost()` closes when it dies; `0` turns it off. One round trip per interval on the held connection. |
| `WithLogger`, `WithMetrics`, `WithSpanStarter`, `WithTraceIDExtractor` | off | Observability hooks. A trace ID sets the session's `application_name` to `lock:<name>\|trace:<id>` while the lock is held. |

No TTL (sessions handle expiry), no key prefix string (integer keyspace; use offset).

## Use cases

### 1. Cron-singleton across N replicas

```go
locks := pglock.NewFactory(pool)

err := locks.WithLock(ctx, "midnight-billing", processBilling)
if errors.Is(err, pglock.ErrLocked) {
    return nil // another replica owns it
}
return err
```

### 2. Inspecting a held lock from SQL

`pg_locks` shows everyone holding advisory locks:

```sql
-- pg_locks splits a bigint advisory key into classid (high 32 bits)
-- and objid (low 32 bits), with objsubid = 1.
SELECT pid, granted
FROM pg_locks
WHERE locktype = 'advisory' AND objsubid = 1
  AND ((classid::bigint << 32) | objid::bigint) = $1; -- holder.Key()
```

This is great for "is the cron actually running?" debugging — no
marker file to read, just SQL.

### 3. Namespacing keyspace

If your app already uses `pg_advisory_lock` for other purposes:

```go
const pglockKeyspace = 0x1000_0000_0000_0000
locks := pglock.NewFactory(pool, pglock.WithKeyOffset(pglockKeyspace))
```

All callers of the same lock name MUST pass the same offset.
Treat it as a deploy-time constant.

### 4. Backend-agnostic — accept lock.Locker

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

## Operational notes

### Connection pool sizing

Each `Holder` keeps a connection out of the pool for the lifetime
of the lock. If you hold many concurrent locks, you need a
correspondingly large pool. Math:

```
MaxConns ≥ max simultaneous Holders + headroom for normal queries
```

For most apps the existing pool is plenty. For services with
hundreds of simultaneous lock holders, increase `MaxConns`.

### Inspecting all advisory locks

```sql
SELECT pid, mode, granted,
       (classid::bigint << 32) | objid::bigint AS key
FROM pg_locks
WHERE locktype = 'advisory' AND objsubid = 1;
```

Cross-reference with `pg_stat_activity`:

```sql
SELECT s.pid, s.application_name, s.state,
       (l.classid::bigint << 32) | l.objid::bigint AS key
FROM pg_locks l
JOIN pg_stat_activity s USING (pid)
WHERE l.locktype = 'advisory' AND l.objsubid = 1;
```

### Force-releasing

You can run `SELECT pg_advisory_unlock_all()` to release all
advisory locks held by your session — but only YOUR session.
For administrators wanting to release someone else's lock,
terminate the holder's session:

```sql
SELECT pg_terminate_backend(<pid>);
```

The advisory lock releases automatically when the session ends.

### Debugging "stuck" locks

A "stuck" pglock usually means a connection that didn't close
cleanly. Check `pg_stat_activity` for connections that have been
idle for a long time. The session may be alive (holding the
lock) but doing nothing — your application has lost track of it.

`pgxpool.Config.MaxConnIdleTime` does not help here: it only closes idle connections sitting in the pool, and a Holder's connection is checked out. Find the holder with the queries above and fix the code path that never releases; as a last resort `pg_terminate_backend(<pid>)` drops the lock.

## Flaws

See [`docs/flaws.md` §pglock](../flaws.md#pglock) for the full
list. Highlights:

- **One connection per held lock** — pool sizing matters (and a full pool makes Acquire wait for a connection until ctx ends).
- **Postgres connection drops release the lock** — the Holder notices at its next health check (`Lost()` closes), but until then your code may keep running thinking it holds the lock. Mitigation for writes: [`pgleaselock`](./pgleaselock.md), whose fence your transaction checks.
- **String → int64 hash collision** — possible but vanishingly
  rare (3e-8 at 1M names).
- **Fencing token not stored**: `Token()` is `txid_current()` at
  Acquire; nothing else can compare against it.
- **Semaphore slots are adjacent keys** — every caller must pass the same `n`.

## Migration

From raw `pg_advisory_lock` SQL or `nikolaydubina/go-pglock` —
see [`docs/migration.md`](../migration.md).
