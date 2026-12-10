# pgleaselock — guide

> Postgres lease kept as a row, on `database/sql`. An expiry time and a stored fence that rises by one on every taking and never goes back. Holds no connection between calls; any transaction can check the fence.

## When to use pgleaselock

**Pick pgleaselock when:**

- You already run Postgres, and
- the lock must **outlive a connection**: a long job that runs as many transactions, or an app behind a pooler in transaction mode (PgBouncer and similar), or
- your writes must **commit only while you still hold the lock**: the fence is checked and held inside your own transaction, or
- your application is on **`database/sql`** and wants to share its own `*sql.DB` (the module imports no driver), or
- you need **several locks at once** without deadlocks (`AcquireAll`).

**Pick [`pglock`](./pglock.md) instead when:**

- Instant release on a crash matters most (pglock releases when the session ends; pgleaselock waits for the TTL).
- You want nothing to set up and no TTL to size, and holding one pgx connection per lock is fine.

| | `pglock` | `pgleaselock` |
|---|---|---|
| Mechanism | `pg_try_advisory_lock` (session) | row with expiry + fence |
| Driver | pgx (`*pgxpool.Pool`) | `database/sql` (`*sql.DB`) |
| Connection held while locked | yes | no |
| Pooler in transaction mode | no | yes |
| Crash recovery | immediate | after the TTL |
| Fence | `txid_current()` at acquire, stored nowhere | stored per name, +1 per take |
| Fence check in another transaction | no | yes (`VerifyTx`) |
| Setup | none | `Migrate` once |

## Quickstart

```go
import (
    "context"
    "database/sql"
    "errors"
    "time"

    _ "github.com/jackc/pgx/v5/stdlib" // or lib/pq: your choice
    "github.com/ubgo/lock/pgleaselock"
)

func export(ctx context.Context, db *sql.DB) error {
    locks := pgleaselock.NewFactory(db, pgleaselock.WithTTL(time.Minute))
    if err := locks.Migrate(ctx); err != nil { // idempotent; run at startup
        return err
    }

    err := locks.WithLock(ctx, "widgets-export", func(ctx context.Context) error {
        return runExport(ctx)
    }, pgleaselock.WithRenewInterval(20*time.Second))
    if errors.Is(err, pgleaselock.ErrLocked) {
        return nil // another worker holds it
    }
    return err
}
```

## How it works

One row per lock name in a table you create with `Migrate`, or with your application's one `migrate.Auto` call through `Contribution` (default `ubgo_lock_leases`; `WithTable` changes it, `schema.table` allowed). The table is declared in Go, in `pgleaselock/table_lease.go`, and is the one every release has made:

```sql
CREATE TABLE IF NOT EXISTS ubgo_lock_leases (
    name        text        PRIMARY KEY,
    fence       bigint      NOT NULL CHECK (fence > 0),
    owner       text        NOT NULL DEFAULT '',
    expires_at  timestamptz,           -- NULL once released
    acquired_at timestamptz NOT NULL,
    updated_at  timestamptz NOT NULL
);
```

Its names, the table, `ubgo_lock_leases_pkey` and `ubgo_lock_leases_fence_check`, are the ones [entgo.io/ent](https://entgo.io) gives the type `UbgoLockLease`, so a later move to ent renames nothing ([ent naming](../design/ent-naming.md)).

| Call | What it does in SQL |
|---|---|
| `Acquire` | One statement. Locks the existing row with `FOR UPDATE SKIP LOCKED`; if the lease is released or expired, sets fence = fence + 1 and a new expiry; if the name is new, inserts it with fence 1. When nothing is taken, the same statement reads the held row (no lock, no wait) and Acquire returns `ErrLocked` as a `*LeaseError` with that key's fence, expiry and owner. |
| `Extend` | `UPDATE ... SET expires_at = now + ttl WHERE name = $1 AND fence = $2 AND expires_at > now`. |
| `Release` | Sets `expires_at = NULL` where the fence is still ours. The row and the fence stay. |
| `VerifyTx` | `SELECT fence, expires_at ... FOR SHARE` inside your transaction, then compares. |
| `AcquireAll` | One transaction: the `Acquire` statement for each name in sorted order; any `ErrLocked` rolls everything back and is returned as a `*LeaseError` for the first held key in sorted order. |
| `Migrate` | `migrate.Auto` from [sqlb](https://github.com/ubgo/sqlb/blob/main/contrib/migrate/README.md#auto-mode) over the declared table: creates it on a fresh database, records an existing one, under the ledger `sqlb_migrations` (in the lease table's schema for a schema-qualified name) and its lock. |

**Never waits on another transaction.** Because the row is locked with `SKIP LOCKED`, a row held by someone's fenced transaction counts as taken: `Acquire` returns `ErrLocked` at once instead of waiting. This also means an abandoned `Acquire` (context cancelled, client gone) cannot sit on the server and take the lease later.

**Clock.** `now` is the database's `clock_timestamp()` by default. All clients read one clock, so skew between application hosts cannot give two holders the same lease. `WithClock(fn)` injects a Go clock for tests; every process sharing a table must use the same clock.

**Transaction ids.** Every `Acquire`, `Extend` and `Release` writes a row, so each uses one transaction id, like any `UPDATE`.

## The fence

`Holder.Token()` is the fence. It is stored in the row, rises by exactly one on every successful take, never goes back (Release keeps it, failed takes and rolled-back `AcquireAll`s do not move it), and is never zero.

### Check and hold the fence in your own transaction

```go
tx, err := db.BeginTx(ctx, nil)
if err != nil {
    return err
}
defer tx.Rollback()

if err := holder.VerifyTx(ctx, tx); err != nil {
    var le *pgleaselock.LeaseError
    if errors.As(err, &le) {
        log.Printf("lease %s: my fence %d, current %d", le.Key, le.Fence, le.CurrentFence)
    }
    return err // ErrLockLost or ErrLeaseExpired
}
if _, err := tx.ExecContext(ctx, `UPDATE widgets SET exported = true WHERE batch = $1`, batch); err != nil {
    return err
}
return tx.Commit()
```

After a nil `VerifyTx` the lease row stays locked `FOR SHARE` until `tx` ends, so nobody can take the lease over before your writes commit, even if the lease expires meanwhile. A stale holder (paused past its TTL while someone else took over) gets `ErrLockLost` and rolls back.

### From a process that has only the key and the fence

```go
err := locks.VerifyTx(ctx, tx, key, fence) // key = holder.Key(), fence = holder.Token()
```

## Use cases

### 1. A long job across many transactions, behind a pooler

```go
holder, err := locks.Acquire(ctx, "nightly-rollup",
    pgleaselock.WithTTL(2*time.Minute),
    pgleaselock.WithRenewInterval(30*time.Second))
if err != nil {
    return err
}
defer holder.Release()

for _, day := range days {
    select {
    case <-holder.Lost():
        return holder.Err() // auto-renew found the lease gone: stop
    default:
    }
    if err := rollupDay(ctx, db, holder, day); err != nil { // VerifyTx inside
        return err
    }
}
```

No connection is held between steps, so a pooler in transaction mode is fine and a dropped connection does not drop the lock.

### 2. Several resources at once

```go
group, err := locks.AcquireAll(ctx, []string{"tenant-bob", "tenant-alice"})
var le *pgleaselock.LeaseError
if errors.As(err, &le) && errors.Is(err, pgleaselock.ErrLocked) {
    // one is busy; nothing was taken
    log.Printf("%s is being written by %q until %v", le.Key, le.Owner, le.ExpiresAt)
    return nil
}
if err != nil {
    return err
}
defer group.Release()
```

A refused `Acquire` or `AcquireAll` names the lease in the way: the `*LeaseError` (which unwraps to `ErrLocked`) carries the held `Key` (for `AcquireAll`, the first held key in sorted order), its `CurrentFence`, `ExpiresAt` and `Owner`, read by the statement that found it held. Reporting "this table is being written by another worker until T" needs no `Inspect` call, which would cost a round trip and could race with the holder's release. `CurrentFence` is 0 only when no row was visible yet (another caller's first insert of a new key still in flight).

Names are de-duplicated and sorted; `Group.VerifyTx`, `Extend` and `Release` work in the same order, so overlapping callers cannot deadlock.

### 3. Semaphore

```go
locks := pgleaselock.NewFactory(db, pgleaselock.WithMaxConcurrent(3))
```

Each slot is its own row (`<name>:0` .. `<name>:2`) with its own fence. Every caller must pass the same `n`. `AcquireAll` does not support it.

### 4. Backend-agnostic code

```go
var l lock.Locker = locks.AsLocker() // ErrLocked → lock.ErrLocked
```

## Options

| Option | Default | Purpose |
|---|---|---|
| `WithTTL(d)` | 30s | Lease duration (at least 1µs). |
| `WithRenewInterval(d)` | 0 (off) | Auto-renew; must be shorter than the TTL. |
| `WithTable(name)` | `ubgo_lock_leases` | Lease table, plain identifiers, quoted exactly as given. |
| `WithClock(fn)` | database clock | Tests only. |
| `WithOwner(s)` | `<hostname>:<pid>` | Stored in `owner`. |
| `WithMaxConcurrent(n)` | 1 | Semaphore. |
| `WithMetrics`, `WithSpanStarter`, `WithLogger`, `WithTraceIDExtractor` | none | Observability; the trace ID is appended to `owner`. |

Full API: [`pgleaselock/README.md`](../../pgleaselock/README.md) and pkg.go.dev.

## Operational notes

```sql
-- Who holds what
SELECT name, fence, owner, expires_at, expires_at > clock_timestamp() AS held
FROM ubgo_lock_leases ORDER BY name;

-- Force-release; the next taker gets fence + 1
UPDATE ubgo_lock_leases SET expires_at = NULL WHERE name = 'widgets-export';
```

Do not delete rows of names still in use: that resets the fence to 1.

## Flaws

See [`docs/flaws.md` §pgleaselock](../flaws.md#pgleaselock). Highlights: crash recovery waits for the TTL; an open fenced transaction blocks takeover; rows are kept forever; one table and one clock per deployment; not reentrant.
