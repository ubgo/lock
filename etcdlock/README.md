# etcdlock

> etcd-backed distributed advisory lock with Raft-strong consistency.
> Lease-based crash safety and globally monotonic fencing tokens (the etcd revision), on etcd's `concurrency.Mutex`.

```bash
go get github.com/ubgo/lock/etcdlock
```

Part of the [`ubgo/lock` family](#sister-modules).

## Quick start

```go
import (
    "context"
    "errors"
    "time"

    clientv3 "go.etcd.io/etcd/client/v3"
    "github.com/ubgo/lock/etcdlock"
)

func main() {
    cli, err := clientv3.New(clientv3.Config{
        Endpoints:   []string{"etcd-1:2379", "etcd-2:2379", "etcd-3:2379"},
        DialTimeout: 5 * time.Second,
    })
    if err != nil { panic(err) }
    defer cli.Close()

    locks := etcdlock.NewFactory(cli, etcdlock.WithTTL(60*time.Second))

    err = locks.WithLock(ctx, "nightly-import", func(ctx context.Context) error {
        return runImport(ctx)
    })
    if errors.Is(err, etcdlock.ErrLocked) {
        return // another holder; skip
    }
}
```

## How it works

Built on top of `go.etcd.io/etcd/client/v3/concurrency`:

1. **Acquire** grants a lease with the configured TTL (using the Acquire ctx) and starts an etcd Session on it (auto-keepalive goroutine). The keepalive runs until `Release`, not until the Acquire ctx ends.
2. Constructs a `concurrency.Mutex` over a per-name prefix.
3. Calls `Mutex.TryLock(ctx)` — non-blocking; returns
   `concurrency.ErrLocked` if somebody else owns the prefix.
4. Translates that into our family's `etcdlock.ErrLocked`.
5. Captures the revision in the TryLock response header (the create revision of the holder's key) as the fencing token. With a trace ID configured, the key's value is then set to `trace:<id>`.

Acquire is not reentrant: a second Acquire of a held name, from the same process too, gets a new session and returns `ErrLocked`. `TryLock` does not queue, so there is no fairness between callers.

The session's lease is auto-keep-alived by the etcd client until `Release`. If the holder process crashes (or partitions away from the etcd cluster long enough), the lease expires after the TTL and etcd deletes the holder's key automatically — the next Acquire wins. When the session ends while the lock is held (lease expired or revoked, client closed), the Holder closes `Holder.Lost()` and `Holder.Err()` wraps `etcdlock.ErrLockLost`; a revoke or expiry is noticed at the next keepalive response (about every TTL/3), a partition about one TTL after the last successful keepalive. Use the fencing token where you write. `Release` unlocks and revokes the lease and returns `ErrLockLost` after a loss. `Release()` runs on its own background context bounded by 5s (`lock.ReleaseTimeout`, the library-wide release rule). `ReleaseContext(ctx)` (and `WithLock`, which releases with the ctx it was given) runs the release on a context detached from ctx and bounded the same way, so an ended ctx — a job that ran until its deadline — still frees the lock; ctx only bounds how long the caller waits (if it ends mid-release, the call returns `ctx.Err()` and the release finishes in the background). The `AsLocker` adapter's `Release()` follows the same rule and also exposes `ReleaseContext`, `Lost` and `Err`, so `lock.ReleaseContext(ctx, h)` and `lock.Lost(h)` work through `lock.Locker`.

## Why etcdlock vs the rest of the family?

| | This module | redislock | pglock |
|---|---|---|---|
| Consistency | ✅ Raft (CP) | weakly (AP) | ACID via single primary |
| Fencing tokens | etcd revision (globally monotonic) | Per-name counter with a server-clock floor | `txid_current()` at acquire (not stored) |
| Need extra infra | etcd cluster | Redis | Postgres |
| TTL to tune | yes | yes | none (session) |

**Pick `etcdlock` when** correctness across a multi-host cluster is
the primary requirement — you'd rather an Acquire fail clean than
accidentally let two holders run. Raft makes the safety story
unambiguous.

## API at a glance

| Symbol | Purpose |
|---|---|
| `New(cli, name, opts...) *Lock` | Construct a single-name lock. |
| `NewFactory(cli, opts...) *Factory` | Multi-name factory. |
| `Lock.Acquire(ctx, opts...) (*Holder, error)` | Take the lock. |
| `Factory.Acquire(ctx, name, opts...) (*Holder, error)` | Same, factory-scoped. |
| `Factory.WithLock(ctx, name, fn, opts...) error` | Acquire → fn → Release. |
| `WithLock(ctx, fl, fn, opts...) error` | Standalone form. |
| `Factory.AsLocker() lock.Locker` / `Lock.AsLocker()` | Backend-agnostic. |
| `Holder.Release() error` / `Holder.ReleaseContext(ctx) error` | Idempotent. Unlock + revoke the lease. Lease also expires on TTL. |
| `Holder.Token() uint64` | etcd revision at which the lock was won (globally monotonic fence). |
| `Holder.Lost() <-chan struct{}` / `Holder.Err() error` | Closed when the session ends while held (`lock.LossNotifier`). |
| `Holder.LeaseID() clientv3.LeaseID` | The lease the lock key is attached to. |
| `Holder.Key() string` | Underlying etcd key. |
| `WithTTL(d)` | Lease TTL. Default 30s. Values below 5s are raised to 5s; whole seconds. |
| `WithKeyPrefix(s)` | Default `/ubgo/etcdlock`. Keys are `<prefix>/<name>/<lease-id>` (`<prefix>/<name>/<slot>/<lease-id>` in semaphore mode). |
| `WithMaxConcurrent(n)` | Semaphore mode: up to `n` holders, one mutex prefix per slot. Default 1. Every caller of a name must pass the same `n`. |
| `WithLogger`, `WithMetrics`, `WithSpanStarter`, `WithTraceIDExtractor` | Observability hooks; a trace ID is stored as the lock key's value (`trace:<id>`). |
| `ErrLocked` | `etcdlock.ErrLocked` (not `lock.ErrLocked`; the `AsLocker` adapter translates). |

## Examples

### Cron-singleton across replicas

```go
locks := etcdlock.NewFactory(cli, etcdlock.WithTTL(30*time.Second))

err := locks.WithLock(ctx, "midnight-billing", processBilling)
if errors.Is(err, etcdlock.ErrLocked) {
    return nil // another replica owns it
}
return err
```

### Globally-monotonic fencing

etcd's revision is monotonic across the entire etcd cluster
— a stronger guarantee than a per-name counter. Useful for downstream
"reject stale write" patterns where multiple lock names need to be
totally ordered:

```go
holder, _ := locks.Acquire(ctx, "payment-export-1")
defer holder.Release()
fence1 := holder.Token() // e.g. 4172

holder2, _ := locks.Acquire(ctx, "payment-export-2")
defer holder2.Release()
fence2 := holder2.Token() // > 4172, even though it's a different lock name
```

### Backend-agnostic — accept `lock.Locker`

```go
import "github.com/ubgo/lock"

type Service struct {
    locks lock.Locker
}

// Wire etcdlock for prod:
//   svc := &Service{locks: etcdlock.NewFactory(cli).AsLocker()}
//
// Wire memlock for tests:
//   svc := &Service{locks: memlock.NewFactory().AsLocker()}
```

## Testing your code that uses etcdlock

Tests in this repo gate on `ETCDLOCK_TEST_ENDPOINTS`:

```bash
ETCDLOCK_TEST_ENDPOINTS="localhost:2379" go test ./...
```

CI runs against an etcd:v3.5 service container.

## Sister modules

| Module | When to pick |
|---|---|
| **`ubgo/lock/etcdlock`** *(this)* | Multi-host. Strong consistency. Can run an etcd cluster. |
| `ubgo/lock/redislock` | Multi-host. AP semantics OK. |
| `ubgo/lock/pglock` | Multi-host. Already running Postgres. |
| `ubgo/lock/pgleaselock` | Multi-host. Postgres lease row with a stored fence. |
| `ubgo/lock/flock` | Single-host. Kernel-fenced. |
| `ubgo/lock/filelock` | Single-host. Operator-readable marker. |
| `ubgo/lock` | Shared interface. Backend-agnostic code. |

## License

Apache-2.0 — see [`LICENSE`](LICENSE).
