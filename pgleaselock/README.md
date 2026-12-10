# pgleaselock

> Postgres lease kept as a row, on `database/sql`. An expiry time and a stored fence that rises by one on every taking and never goes back. Holds no connection between calls, and any transaction can check the fence.

```bash
go get github.com/ubgo/lock/pgleaselock
```

Part of the [`ubgo/lock` family](../README.md). The module imports no database driver: you pass your own `*sql.DB`, opened with any Postgres driver (pgx's `stdlib` adapter, `lib/pq`).

## Quick start

```go
import (
    "context"
    "database/sql"
    "errors"
    "time"

    _ "github.com/jackc/pgx/v5/stdlib" // or any Postgres driver
    "github.com/ubgo/lock/pgleaselock"
)

func run(ctx context.Context, db *sql.DB) error {
    locks := pgleaselock.NewFactory(db,
        pgleaselock.WithTTL(time.Minute),
        pgleaselock.WithRenewInterval(20*time.Second), // optional auto-renew
    )
    if err := locks.Migrate(ctx); err != nil { // once, at startup; idempotent
        return err
    }

    holder, err := locks.Acquire(ctx, "widgets-export")
    if errors.Is(err, pgleaselock.ErrLocked) {
        return nil // another worker holds it
    }
    if err != nil {
        return err
    }
    defer holder.Release()

    for _, batch := range batches {
        tx, err := db.BeginTx(ctx, nil)
        if err != nil {
            return err
        }
        // Lock the lease row for this transaction and check the fence.
        if err := holder.VerifyTx(ctx, tx); err != nil {
            _ = tx.Rollback() // ErrLockLost / ErrLeaseExpired: stop
            return err
        }
        if err := writeBatch(ctx, tx, batch); err != nil {
            _ = tx.Rollback()
            return err
        }
        if err := tx.Commit(); err != nil { // commits only while the lease is ours
            return err
        }
    }
    return nil
}
```

## How it works

Each lock name is one row:

| Column | Meaning |
|---|---|
| `name` | Lock name (primary key). In semaphore mode, `<name>:<slot>`. |
| `fence` | Fencing token. +1 on every successful take; never goes back. |
| `owner` | Who took it (`<hostname>:<pid>` by default; informational). |
| `expires_at` | Lease expiry. `NULL` once released. |
| `acquired_at`, `updated_at` | When the current fence was taken / last written. |

- **Acquire** is one statement. It takes the row over when the previous lease is released or expired (fence + 1), or inserts it with fence 1 when the name is new. A live lease returns `ErrLocked`. The existing row is locked with `FOR UPDATE SKIP LOCKED`, so Acquire never waits on another transaction: a row that a fenced transaction has locked counts as held.
- **Extend** pushes `expires_at` to now + TTL while the fence is still ours and the lease is live. An expired lease is not revived (`ErrLeaseExpired`): acquire again.
- **Release** sets `expires_at` to `NULL` and keeps the row, so the fence survives and the next taker gets fence + 1.
- **VerifyTx** runs `SELECT ... FOR SHARE` on the lease row inside your transaction. It fails with a typed error when the fence is not yours (`ErrLockLost`) or the lease is no longer live (`ErrLeaseExpired`). On success the row stays locked until your transaction ends, so no one can take the lease over before your writes commit, even if the lease expires in the meantime.

No call keeps a connection: each is one short statement, or one short transaction for `AcquireAll` (and `Migrate`'s few, one per change). That makes it safe behind a pooler in transaction mode and for jobs that span many transactions.

### Clock

By default expiry is computed and compared with the **database clock** (`clock_timestamp()`). Every client on every host reads the same clock, so clock skew between application hosts cannot let two holders both believe they hold the lease. `WithClock(fn)` replaces it with a Go function for tests that need to move time without sleeping. Never mix clocks between processes that share a table.

## The table and auto mode

The lease table is declared once, in Go, in [`table_lease.go`](table_lease.go) (one column per line, then its key and its check), with [sqlb](https://github.com/ubgo/sqlb)'s `CREATE TABLE` builders, and handed to [`contrib/migrate`'s auto mode](https://github.com/ubgo/sqlb/blob/main/contrib/migrate/README.md#auto-mode) as a contribution. Both add only `github.com/ubgo/sqlb` and `github.com/ubgo/sqlb/contrib/migrate` to your build, two modules with no third-party dependency.

- **On its own**, `Migrate` (or `Factory.Migrate`) is one call at startup, as before. It runs `migrate.Auto` over the lease table: a fresh database gets the table, and every run records what it did in the ledger table `sqlb_migrations`, under that ledger's lock, so many processes may call it at once. The ledger sits beside the lease table: in its schema for `WithTable("app.leases")`, so the role needs `CREATE` on that schema only, and else in the connection's `search_path` schema.
- **In an application on auto mode**, pass `Contribution` to your one `migrate.Auto` call beside your own modules' contributions, so the whole database is on one ledger, and do not call `Migrate`:

```go
leases, err := pgleaselock.Contribution(pgleaselock.WithTable("app_leases")) // the options the locks use
if err != nil {
    return err
}
_, err = migrate.Auto(ctx, db, migrate.Config{Dialect: pg.Dialect{}}, orders.Contribution(), leases)
```

The ledger owner is `ubgo/lock/pgleaselock`, and `ubgo/lock/pgleaselock@<table>` for a table set with `WithTable`, so two lease tables in one database are two owners. Its `Generation` is 1, the table every release has created; a later change to the table raises it and becomes a change auto mode applies, instead of a statement you write.

**Names.** The table, its key and its check carry the names [entgo.io/ent](https://entgo.io) gives them (`ubgo_lock_leases` is ent's table for the type `UbgoLockLease`), so an application that later describes its database with ent renames nothing; see [ent naming](../docs/design/ent-naming.md).

**Upgrading.** A table an earlier release made with `CREATE TABLE IF NOT EXISTS` has no ledger row. The first `Migrate` or `Auto` of this release finds it equal to the declaration, changes nothing and records it with one row; later runs write nothing. An older release's `Migrate` still starts beside it: it only creates the table if it is missing.

## Which Postgres backend: `pglock` or `pgleaselock`?

| | `pglock` | `pgleaselock` |
|---|---|---|
| Mechanism | `pg_try_advisory_lock` (session) | row with expiry + fence |
| Driver | pgx (`*pgxpool.Pool`) | `database/sql` (`*sql.DB`), any driver |
| Connection held while locked | yes, one per held lock | no |
| Pooler in transaction mode | no | yes |
| Crash recovery | immediate, when the session ends | after the TTL |
| TTL to size | none | yes (with `Extend` or auto-renew) |
| Fencing token | `txid_current()` at acquire, stored nowhere | stored per name, +1 per take |
| Fence checkable inside another transaction | no | yes (`VerifyTx`) |
| Several locks in one call | no | `AcquireAll` (sorted, all or nothing) |
| Reentrant | no (each Acquire uses its own session) | no |
| Setup | none | `Migrate` once |

**Pick `pglock`** for short critical sections where instant release on crash matters more than anything else, and holding one connection per lock is fine.

**Pick `pgleaselock`** when the lock must outlive a connection (a long job across many transactions, a pooler in transaction mode), when your writes must commit only while you still hold the lock (fence checked in your own transaction), or when your application uses `database/sql`.

## API at a glance

```go
// Setup
func Migrate(ctx context.Context, db *sql.DB, opts ...Option) error
func Contribution(opts ...Option) (migrate.Contribution, error)
func NewFactory(db *sql.DB, opts ...Option) *Factory
func New(db *sql.DB, name string, opts ...Option) *Lock

// Factory
func (f *Factory) Migrate(ctx context.Context) error
func (f *Factory) Contribution() (migrate.Contribution, error)
func (f *Factory) Acquire(ctx context.Context, name string, opts ...Option) (*Holder, error)
func (f *Factory) AcquireAll(ctx context.Context, names []string, opts ...Option) (*Group, error)
func (f *Factory) WithLock(ctx context.Context, name string, fn func(context.Context) error, opts ...Option) error
func (f *Factory) VerifyTx(ctx context.Context, tx *sql.Tx, key string, fence uint64, opts ...Option) error
func (f *Factory) Inspect(ctx context.Context, key string, opts ...Option) (Lease, error)
func (f *Factory) AsLocker() lock.Locker

// Lock (single name)
func (l *Lock) Acquire(ctx context.Context, opts ...Option) (*Holder, error)
func (l *Lock) Name() string
func (l *Lock) AsLocker() lock.Locker
func WithLock(ctx context.Context, l *Lock, fn func(context.Context) error, opts ...Option) error

// Holder
func (h *Holder) Token() uint64 // the fence
func (h *Holder) Key() string
func (h *Holder) Name() string
func (h *Holder) ExpiresAt() time.Time
func (h *Holder) Extend(ctx context.Context) error
func (h *Holder) VerifyTx(ctx context.Context, tx *sql.Tx) error
func (h *Holder) Release() error
func (h *Holder) ReleaseContext(ctx context.Context) error
func (h *Holder) Lost() <-chan struct{}
func (h *Holder) Err() error

// Group (AcquireAll), in sorted key order
func (g *Group) Keys() []string
func (g *Group) Holders() []*Holder
func (g *Group) Holder(key string) *Holder
func (g *Group) VerifyTx(ctx context.Context, tx *sql.Tx) error
func (g *Group) Extend(ctx context.Context) error
func (g *Group) Release() error
func (g *Group) ReleaseContext(ctx context.Context) error
func (g *Group) Lost() <-chan struct{}
func (g *Group) Err() error
```

### Options

| Option | Default | Purpose |
|---|---|---|
| `WithTTL(d)` | 30s | Lease duration. |
| `WithRenewInterval(d)` | 0 (off) | Auto-renew every `d` until Release; must be shorter than the TTL. A renew that finds the lease gone closes `Holder.Lost()`. |
| `WithTable(name)` | `ubgo_lock_leases` | Lease table; `schema.table` allowed (the schema must exist). Plain identifiers only, quoted exactly as given. |
| `WithClock(fn)` | database clock | Replace the clock (tests). |
| `WithOwner(s)` | `<hostname>:<pid>` | Text stored in the `owner` column. |
| `WithMaxConcurrent(n)` | 1 | Semaphore: up to `n` holders, one row per slot. Not supported by `AcquireAll`. |
| `WithMetrics`, `WithSpanStarter`, `WithLogger`, `WithTraceIDExtractor` | none | Family-wide observability hooks. The trace ID is appended to `owner`. |

### Errors

| Error | When |
|---|---|
| `ErrLocked` | Acquire / AcquireAll: the lease is live, or its row is locked by a fenced transaction. Returned as a `*LeaseError` that names the held key. Mapped to `lock.ErrLocked` by `AsLocker`. |
| `ErrLockLost` | The fence moved: someone else took the lease. |
| `ErrLeaseExpired` | The fence is still yours but the lease expired or was released. |
| `ErrReleased` | `Extend` after `Release`. |
| `*LeaseError` | Carries key, your fence, the current fence, expiry and owner; unwraps to `ErrLocked`, `ErrLockLost` or `ErrLeaseExpired`. For `ErrLocked` it describes the lease in the way (for `AcquireAll`, the first held key in sorted order; in semaphore mode, slot 0), read by the same statement that found it held, so no `Inspect` round trip is needed and nothing races with the holder's release. |

## Several locks at once

```go
group, err := locks.AcquireAll(ctx, []string{"tenant-bob", "tenant-alice"})
var le *pgleaselock.LeaseError
if errors.As(err, &le) && errors.Is(err, pgleaselock.ErrLocked) {
    // one of them is busy; nothing was taken, no fence moved
    log.Printf("%s is held by %q (fence %d) until %v", le.Key, le.Owner, le.CurrentFence, le.ExpiresAt)
    return nil
}
if err != nil {
    return err
}
defer group.Release()

tx, _ := db.BeginTx(ctx, nil)
if err := group.VerifyTx(ctx, tx); err != nil { // rows locked in sorted order
    _ = tx.Rollback()
    return err
}
```

Names are de-duplicated and taken in sorted order in one transaction, all or nothing. `Group.VerifyTx` also locks the rows in sorted order, so two callers working on overlapping sets in any order cannot deadlock.

## Fence from another process

The fence is in the row, so code that receives only the key and the token (for example a worker handed the job) can check it:

```go
err := locks.VerifyTx(ctx, tx, key, fence)
```

## Operational notes

```sql
-- Who holds what
SELECT name, fence, owner, expires_at, expires_at > clock_timestamp() AS held
FROM ubgo_lock_leases ORDER BY name;

-- Force-release (the next taker gets fence + 1)
UPDATE ubgo_lock_leases SET expires_at = NULL WHERE name = 'widgets-export';
```

Rows are never deleted by the library: the row is what keeps the fence from going back. Deleting a row resets that name's fence to 1, which breaks fencing for anyone still checking an older token; do it only for names no longer in use.

Every Acquire, Extend and Release is a write, so each uses a transaction id, like any `UPDATE`.

## Flaws

- **Crash recovery waits for the TTL.** A dead holder's lease stays until it expires; `pglock` releases instantly on session end.
- **An open fenced transaction blocks takeover**, even after expiry, and makes the holder's own `Extend`/`Release` wait. Keep such transactions short.
- **Not reentrant.** Acquiring a held name again returns `ErrLocked`, in the same process too.
- **Release does not need a live context.** `Release()` runs on its own background context bounded by 5s (`lock.ReleaseTimeout`, the library-wide release rule). `ReleaseContext(ctx)` (and `WithLock`, which releases with the ctx it was given) runs the release on a context detached from ctx and bounded the same way, so an ended ctx — a job that ran until its deadline — still frees the lock; ctx only bounds how long the caller waits (if it ends mid-release, the call returns `ctx.Err()` and the release finishes in the background). The `AsLocker` adapter's `Release()` follows the same rule and also exposes `ReleaseContext`, `Lost` and `Err`, so `lock.ReleaseContext(ctx, h)` and `lock.Lost(h)` work through `lock.Locker`.
- **One table, one clock.** Every process sharing a table must use the same table name and the same clock.

## Testing your code that uses pgleaselock

Tests in this repo gate on `PGLEASELOCK_TEST_DSN`:

```bash
PGLEASELOCK_TEST_DSN="postgres://user@localhost/db?sslmode=disable" go test -race ./...
```

Each test creates and drops its own table. For unit tests of your own code, use `memlock` behind `lock.Locker`.

### Simulation test

`TestSimulation` plays seeded random runs of acquire, extend, release (also with an ended context), fenced writes, crashes without release and clock jumps (small steps, the exact expiry instant, past the TTL) by three workers on one lease, against a real Postgres with a fake clock. After every step it checks the result and the row against a small model of what the lease must be, and that fences and committed fenced writes never go back. Each seed replays exactly, and a failure prints the seed, the step and the operations that led there.

```bash
# default: 40 seeds x 150 steps (5 seeds with -short)
PGLEASELOCK_TEST_DSN=... go test -run TestSimulation ./...
# a longer run
PGLEASELOCK_TEST_DSN=... PGLEASELOCK_SIM_SEEDS=2000 PGLEASELOCK_SIM_STEPS=300 go test -run TestSimulation ./...
# replay the seed a failure printed
PGLEASELOCK_TEST_DSN=... PGLEASELOCK_SIM_SEED=5 go test -run TestSimulation ./...
```

## Sister modules

| Module | When to pick |
|---|---|
| **`ubgo/lock/pgleaselock`** *(this)* | Multi-host. Postgres lease as a row, fence checkable in a transaction, `database/sql`. |
| `ubgo/lock/pglock` | Multi-host. Postgres advisory lock, instant crash release. |
| `ubgo/lock/redislock` | Multi-host. AP semantics OK. |
| `ubgo/lock/etcdlock` | Multi-host. Strongest consistency. |
| `ubgo/lock/flock` | Single-host. Kernel-fenced. |
| `ubgo/lock/filelock` | Single-host. Operator-readable marker. |
| `ubgo/lock` | Shared interface. Backend-agnostic code. |

## License

Apache-2.0 — see [`LICENSE`](../LICENSE).
