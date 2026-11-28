# ubgo/lock

> **One interface, six backends.** Pick `filelock`, `flock`,
> Redis, Postgres (advisory lock or lease row), or etcd. Swap them with one line.

[![Go Reference](https://pkg.go.dev/badge/github.com/ubgo/lock.svg)](https://pkg.go.dev/github.com/ubgo/lock)
[![Go Report Card](https://goreportcard.com/badge/github.com/ubgo/lock)](https://goreportcard.com/report/github.com/ubgo/lock)
[![codecov](https://codecov.io/gh/ubgo/lock/graph/badge.svg)](https://codecov.io/gh/ubgo/lock)
[![CI](https://github.com/ubgo/lock/actions/workflows/lint.yml/badge.svg)](https://github.com/ubgo/lock/actions)
[![License](https://img.shields.io/badge/license-Apache--2.0-blue.svg)](LICENSE)
[![Latest tag](https://img.shields.io/github/v/tag/ubgo/lock?sort=semver)](https://github.com/ubgo/lock/tags)

A family of named-mutex implementations for Go. Single-host
(`filelock`, `flock`) and distributed (`redislock`, `pglock`,
`pgleaselock`, `etcdlock`) backends share one tiny `Locker` interface — your
caller code swaps backends without changing. Crash recovery, fencing tokens, semaphore mode, and observability hooks ship with every one of the six (the in-memory `memlock` test backend has semaphore mode and tokens, no hooks).

## Table of contents

- [The family at a glance](#the-family-at-a-glance)
- [Why another lock library?](#why-another-lock-library)
- [Pick a backend in 30 seconds](#pick-a-backend-in-30-seconds)
- [Comparison matrix](#comparison-matrix)
- [Which Postgres backend: pglock or pgleaselock?](#which-postgres-backend-pglock-or-pgleaselock)
- [TL;DR for each backend](#tldr-for-each-backend)
- [60-second tour: code that works for every backend](#60-second-tour-code-that-works-for-every-backend)
- [End-to-end use cases](#end-to-end-use-cases)
- [Migrating from a one-off lock library](#migrating-from-a-one-off-lock-library)
- [What's not in scope](#whats-not-in-scope)
- [Documentation](#documentation)

## The family at a glance

```mermaid
graph TB
    subgraph Interface["github.com/ubgo/lock"]
        I[lock.Locker<br/>lock.Holder<br/>lock.ErrLocked]
    end
    subgraph Single host
        FL["filelock<br/><i>marker file</i>"]
        FK["flock<br/><i>flock(2) / LockFileEx</i>"]
    end
    subgraph Distributed
        RL["redislock<br/><i>SET NX EX + Lua</i>"]
        PL["pglock<br/><i>pg_try_advisory_lock</i>"]
        PLL["pgleaselock<br/><i>lease row + stored fence</i>"]
        EL["etcdlock<br/><i>lease + concurrency.Mutex</i>"]
    end
    subgraph Tests + integration
        ML["memlock<br/><i>in-memory drop-in</i>"]
        GC["contrib/gocronlock<br/><i>gocron v2 adapter</i>"]
    end
    FL ---|AsLocker| I
    FK ---|AsLocker| I
    RL ---|AsLocker| I
    PL ---|AsLocker| I
    PLL ---|AsLocker| I
    EL ---|AsLocker| I
    ML ---|AsLocker| I
    GC -.wraps.-> I
```

Each subpath is its **own Go module** with its own `go.mod`. Importing
`github.com/ubgo/lock/redislock` pulls only Redis deps; importing
`github.com/ubgo/lock/pglock` pulls only Postgres deps;
`github.com/ubgo/lock/pgleaselock` pulls none (you bring the driver). **No
forced-deps; no kitchen sink.**

```
github.com/ubgo/lock                           interface  (this module)
github.com/ubgo/lock/filelock                  marker file
github.com/ubgo/lock/flock                     flock(2) / LockFileEx
github.com/ubgo/lock/redislock                 Redis SET NX EX
github.com/ubgo/lock/pglock                    Postgres advisory
github.com/ubgo/lock/pgleaselock               Postgres lease row (database/sql)
github.com/ubgo/lock/etcdlock                  etcd lease + Mutex
github.com/ubgo/lock/memlock                   in-memory test backend
github.com/ubgo/lock/contrib/gocronlock        gocron v2 adapter
```

## Why another lock library?

Because the Go ecosystem has **dozens of one-off lock packages** —
each solving a sliver of the problem with a different API, a
different error model, no shared interface, and usually no path to
swap mechanisms when your infra changes (single-host → distributed).

`ubgo/lock` is the **batteries-included family**:

- **One contract.** All six backends satisfy `lock.Locker`. Your
  service code accepts `lock.Locker` and you swap concrete factories
  at startup. `flock` for local dev → `pglock` in staging →
  `etcdlock` in prod, with zero application-code changes.
- **Production-grade defaults.** Crash recovery, fencing tokens,
  observability hooks, structured logging, periodic stale cleanup.
  Things every "tutorial" lock library forgets.
- **No-surprise semantics.** Every backend's `Acquire` is non-blocking and fails fast on contention. Through the `lock.Locker` interface (`AsLocker()`) that failure is always `lock.ErrLocked`; the concrete backend methods return their own `<backend>.ErrLocked` (pgleaselock wraps it in a `*LeaseError` that says who holds the lock). No backend silently waits. Predictable.
- **Tested across platforms.** The CI workflows (run on demand) test on Linux, macOS and Windows, and run the Postgres and etcd suites against real service containers. Unit tests run in milliseconds via `memlock`.
- **Minimal cores.** The interface module has zero deps. Each
  backend has only the deps it needs (e.g. `pglock` has pgx,
  `redislock` has go-redis — never both).

## Pick a backend in 30 seconds

```mermaid
flowchart TD
    Start([Need a lock?]) --> SingleHost{Single host?}
    SingleHost -- yes --> SingleHostQ{Need<br/>operator-readable markers<br/>/ semaphore<br/>/ fencing tokens?}
    SingleHostQ -- yes --> filelock(["filelock<br/><i>rich operator surface</i>"])
    SingleHostQ -- no --> flock(["flock<br/><i>smaller API, kernel-fenced</i>"])
    SingleHost -- no --> Infra{Already running...}
    Infra -- Postgres --> PgQ{Lock must outlive a connection<br/>/ fence checked in your tx<br/>/ database/sql?}
    PgQ -- no --> pglock(["pglock<br/><i>no TTL, session-tied</i>"])
    PgQ -- yes --> pgleaselock(["pgleaselock<br/><i>lease row, stored fence</i>"])
    Infra -- Redis --> redislock(["redislock<br/><i>AP, tune TTL</i>"])
    Infra -- etcd --> etcdlock(["etcdlock<br/><i>CP, mod_revision fence</i>"])
    Infra -- nothing yet --> WhichInfra((operationally<br/>justify adding<br/>infra))
    style filelock fill:#dbeafe,stroke:#3b82f6,color:#000
    style flock fill:#dbeafe,stroke:#3b82f6,color:#000
    style pglock fill:#dcfce7,stroke:#22c55e,color:#000
    style pgleaselock fill:#dcfce7,stroke:#22c55e,color:#000
    style redislock fill:#dcfce7,stroke:#22c55e,color:#000
    style etcdlock fill:#dcfce7,stroke:#22c55e,color:#000
```

For unit tests, every backend has the same shape — substitute
`memlock.NewFactory()`.

## Comparison matrix

| Concern | filelock | flock | redislock | pglock | pgleaselock | etcdlock |
|---|---|---|---|---|---|---|
| **Scope** | single-host | single-host | multi-host | multi-host | multi-host | multi-host |
| **Crash recovery** | PID probe + stale window + Sweep | Kernel — instant on fd close | TTL expiry | Session close | TTL expiry | Lease expiry |
| **Need extra infra** | none | none | Redis | Postgres | Postgres (one table) | etcd cluster |
| **TTL to tune** | optional | none | yes | none | yes | yes |
| **Reentrant** | no | no | no | no | no | no |
| **Fencing tokens** | per-name sidecar (unique, never 0) | per-name sidecar (unique, never 0) | per-name counter with a server-clock floor | txid at acquire (not stored) | **per-name, stored; checkable in your tx** | **etcd revision at acquire (global)** |
| **Semaphore (`WithMaxConcurrent`)** | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ |
| **Sweep** | ✅ | n/a (kernel cleans) | n/a (TTL cleans) | n/a (session cleans) | n/a (TTL cleans) | n/a (lease cleans) |
| **Lost-lock signal (`lock.LossNotifier`)** | ❌ (`Release` returns `ErrLockLost`) | n/a (cannot be lost) | ✅ when `Extend` finds it gone | ✅ session health check | ✅ when `Extend` / renew / `VerifyTx` find it gone | ✅ session `Done()` |
| **Operator visibility** | rich marker fields | none | `redis-cli GET <key>` | `pg_locks` view | `SELECT` the lease table | `etcdctl get <key>` |
| **Observability hooks** | ✅ slog/metrics/spans | ✅ same | ✅ same | ✅ same | ✅ same | ✅ same |
| **TraceID propagation** | marker debug field | log field only | embedded in SET value | via `application_name` | in `owner` column | in lock key value |
| **Strong consistency** | local-fs only | local-fs only | weakly (AP) | ACID single primary | ACID single primary | ✅ Raft |

## Which Postgres backend: pglock or pgleaselock?

Both run on the Postgres you already have. They make opposite trade-offs:

| | `pglock` | `pgleaselock` |
|---|---|---|
| Mechanism | `pg_try_advisory_lock` (session) | row with expiry + stored fence |
| Driver | pgx (`*pgxpool.Pool`) | `database/sql` (`*sql.DB`), driver of your choice |
| Connection held while locked | yes, one per held lock | no |
| Pooler in transaction mode | no | yes |
| Crash recovery | immediate (session ends) | after the TTL |
| TTL to size | none | yes (`Extend` or auto-renew) |
| Fencing token | `txid_current()` at acquire, stored nowhere | per name, +1 per take, never goes back |
| Check "is this fence still current" in another transaction | no | yes (`VerifyTx`, row locked for your tx) |
| Several locks in one call | no | `AcquireAll` (sorted, all or nothing) |
| Setup | none | `Migrate` once |

**Pick `pglock`** for short critical sections where instant release on a crash matters most and one held connection per lock is fine.

**Pick `pgleaselock`** when the lock must outlive a connection (a long job across many transactions, a pooler in transaction mode), when your writes must commit only while you still hold the lock, or when your application is on `database/sql`. Guide: [`docs/guides/pgleaselock.md`](./docs/guides/pgleaselock.md).

## TL;DR for each backend

| Module | One-line pitch |
|---|---|
| **`lock`** | The contract. Tiny interface (`Acquire` → `Holder` with `Release`), plus the release rule (`ReleaseTimeout`, `ContextReleaser`) and the optional `LossNotifier`. Zero deps. |
| **`lock/filelock`** | Marker file with PID + stale window. Operator-readable; rich features (semaphore, fencing, sweep, observability). The default if you're on one host and want to inspect markers. |
| **`lock/flock`** | Kernel-fenced via `flock(2)` / `LockFileEx`. Smallest API; the kernel handles crash safety. The default if you're on one host and want zero ops. |
| **`lock/redislock`** | Redis `SET NX EX` + Lua-guarded release. Best when you already run Redis and AP semantics are fine. |
| **`lock/pglock`** | Postgres `pg_try_advisory_lock`. Session-tied — no TTL to tune. The default if you already run Postgres. |
| **`lock/pgleaselock`** | Postgres lease kept as a row, on `database/sql`. Stored fence checkable inside your own transaction; holds no connection between calls (pooler-safe); several locks in one sorted call. |
| **`lock/etcdlock`** | etcd lease + `concurrency.Mutex`. Strong (Raft) consistency, globally-monotonic revision fencing. The default when you need rigorous correctness. |
| **`lock/memlock`** | In-memory drop-in for tests. Same `lock.Locker` interface as production. |
| **`lock/contrib/gocronlock`** | Adapter to `github.com/go-co-op/gocron/v2`. Hand any backend to `gocron.WithDistributedLocker`. |

## 60-second tour: code that works for every backend

The whole point of the family interface — your service accepts
`lock.Locker`; wiring picks the backend.

```go
package payments

import (
    "context"
    "errors"

    "github.com/ubgo/lock"
)

type Service struct {
    locks lock.Locker
}

func (s *Service) DailyExport(ctx context.Context) error {
    h, err := s.locks.Acquire(ctx, "daily-export")
    if errors.Is(err, lock.ErrLocked) {
        return nil // another worker is on it; skip
    }
    if err != nil {
        return err
    }
    defer h.Release()

    return s.runExport(ctx)
}
```

Wire any backend at startup:

```go
import (
    "github.com/redis/go-redis/v9"
    "github.com/ubgo/lock/filelock"
    "github.com/ubgo/lock/redislock"
)

// Local dev — file-based, zero infra:
svc := &payments.Service{
    locks: filelock.NewFactory(filelock.WithDir("/var/run/payments")).AsLocker(),
}

// Production — Redis (already deployed):
rdb := redis.NewClient(&redis.Options{Addr: cfg.RedisAddr})
svc := &payments.Service{
    locks: redislock.NewFactory(rdb, redislock.WithTTL(2*time.Minute)).AsLocker(),
}

// Tests — fast in-memory:
import "github.com/ubgo/lock/memlock"
svc := &payments.Service{locks: memlock.NewFactory().AsLocker()}
```

`payments.Service` doesn't import any concrete backend — it depends
only on `github.com/ubgo/lock` (zero-dep interface). The N concrete
backends sit at the wiring layer and never bleed into business
code.

### Releasing, and learning that a lock is gone

`Release()` never depends on a context that may have ended: every backend runs it on its own background context bounded by `lock.ReleaseTimeout` (5s), and the network backends' `ReleaseContext(ctx)` (also used by `WithLock`) runs the release on a context detached from ctx, so a job that ran until its deadline still frees its lock. Through the interface, `lock.ReleaseContext(ctx, h)` uses a holder's `ReleaseContext` when it has one.

Holders that can learn while held that their lock is gone (pglock: the session died; etcdlock: the lease ended; pgleaselock and redislock: an `Extend`, renewal or `VerifyTx` found it taken) implement `lock.LossNotifier` (`Lost() <-chan struct{}`, `Err() error`), and their `AsLocker` adapters forward it. `lock.Lost(h)` returns that channel, or nil (never ready) for backends without one, so one `select` works for every backend:

```go
select {
case <-lock.Lost(h):
    return lock.LostErr(h) // stop: someone else may hold the lock now
case err := <-done:
    return err
}
```

## End-to-end use cases

### 1. Cron-singleton across N replicas of a service

You run 3 replicas of a service in Kubernetes; they all wake up at
midnight to run the same cron. Only one should actually do the work.

```go
locks := redislock.NewFactory(rdb, redislock.WithTTL(10*time.Minute))

err := locks.WithLock(ctx, "midnight-billing", processBilling)
if errors.Is(err, redislock.ErrLocked) {
    log.Info("billing run already in progress on another replica")
    return nil
}
return err
```

Three replicas race; one wins the SET-NX, the other two skip. If the
winner crashes mid-job, the Redis TTL expires after 10min and the
next run takes over. No leader election infra; no ZooKeeper.

### 2. "Skip if already running" — single-host CLI

A nightly import job; you don't want it overlapping itself if a
previous run is slow.

```go
fl := flock.New("nightly-import", flock.WithDir("/var/run"))
holder, err := fl.Acquire(ctx)
if errors.Is(err, flock.ErrLocked) {
    log.Println("previous run still active; skipping")
    return
}
defer holder.Release()
runImport(ctx)
```

`flock` is enough here — single host, kernel-fenced, no TTL to
tune. If the run crashes (kernel panic, OOM, ctrl-C), the kernel
releases the lock when the process descriptor closes; the next
run starts cleanly.

### 3. Fencing tokens — defend against the GC-pause scenario

Process A acquires, gets paused by a long GC, the lock is
auto-reclaimed (TTL expiry), B acquires, then A wakes up and
tries to write with stale data. Without fencing, A's write
overwrites B's. With fencing tokens:

```go
holder, _ := locks.Acquire(ctx, "payment-export")
defer holder.Release()
fence := holder.Token()  // monotonic uint64

if err := s3.PutWithFence(ctx, "payments/today.csv", data, fence); err != nil {
    return err
}
```

The downstream wrapper records the highest token it has seen and
rejects writes with `token < highest`. A's stale write fails; B's
fresh write succeeds. (This is Kleppmann's "How to do distributed
locking" defense, in 8 lines.)

### 4. Long-running job — extend the lease as you go

Default Redis TTL is 30s; your job legitimately runs for 2 hours.
Don't blanket-set TTL=2h (that means crash recovery takes 2h);
instead extend the lease while the job is alive:

```go
holder, _ := locks.Acquire(ctx, "long-export", redislock.WithTTL(2*time.Minute))
defer holder.Release()

go func() {
    t := time.NewTicker(time.Minute)
    defer t.Stop()
    for {
        select {
        case <-ctx.Done():
            return
        case <-t.C:
            if err := holder.Extend(ctx); err != nil {
                cancel() // lock lost — abort
                return
            }
        }
    }
}()

return runLongExport(ctx)
```

Crash recovery still kicks in within 2min if the job dies; healthy
runs hold the lock indefinitely.

### 5. Periodic stale-cleanup (filelock)

In semaphore mode (or after rare crashes), markers can pile up.
Sweep them on a schedule, protected by its own filelock:

```go
go func() {
    t := time.NewTicker(5 * time.Minute)
    defer t.Stop()
    for range t.C {
        locks.WithLock(ctx, "filelock-sweep", func(ctx context.Context) error {
            n, _ := locks.Sweep(ctx)
            slog.Info("filelock sweep", "reclaimed", n)
            return nil
        })
    }
}()
```

### 6. Backend-agnostic tests with `memlock`

```go
func TestProcessPayments(t *testing.T) {
    locks := memlock.NewFactory()
    svc := &payments.Service{locks: locks.AsLocker()}

    if err := svc.DailyExport(context.Background()); err != nil {
        t.Fatal(err)
    }
    // memlock runs in microseconds — no Redis, no Postgres, no filesystem.
}
```

## Migrating from a one-off lock library

The shape is small and consistent enough that migrations are
typically 1-line-per-call-site:

| Was | Now |
|---|---|
| `lock.Lock(); defer lock.Unlock()` | `h, err := locks.Acquire(ctx, "x"); defer h.Release()` |
| `lock.TryLock()` (no error) | `h, err := locks.Acquire(ctx, "x"); errors.Is(err, lock.ErrLocked)` |
| `lock.Lock(timeout)` (blocking) | no blocking variant: retry `locks.Acquire(ctx, "x")` on `ErrLocked` until a `context.WithTimeout(ctx, timeout)` expires (a deadline alone does not make `Acquire` wait) |

For services with many lock names sharing config, the `Factory`
pattern collapses 5 lines of boilerplate to one per call site.

## What's not in scope

- **Reentrant locks.** No backend is reentrant, `pglock` included (it takes its own connection per Acquire). Reentrancy hides design problems; we follow Go's `sync.Mutex` stance — refactor to `xxxLocked()` helpers instead. See [`docs/non-goals.md`](./docs/non-goals.md).
- **Wait-or-block APIs.** Every `Acquire` is non-blocking and returns `ErrLocked` immediately. If you want to wait, retry in a loop bounded by a `context.WithTimeout`. Locks aren't the right tool for serialising long work.
- **Redlock-style multi-master Redis.** `redislock` is single-master
  (Sentinel-friendly). For quorum-correct distributed locking,
  use `etcdlock` — Raft does that job correctly.

## Documentation

Start here: [`docs/README.md`](./docs/README.md) is the full index.

**Per-backend guides** (when to use, full API, worked examples, flaws):

- [`docs/guides/filelock.md`](./docs/guides/filelock.md)
- [`docs/guides/flock.md`](./docs/guides/flock.md)
- [`docs/guides/redislock.md`](./docs/guides/redislock.md)
- [`docs/guides/pglock.md`](./docs/guides/pglock.md)
- [`docs/guides/pgleaselock.md`](./docs/guides/pgleaselock.md)
- [`docs/guides/etcdlock.md`](./docs/guides/etcdlock.md)
- [`docs/guides/memlock.md`](./docs/guides/memlock.md)
- [`docs/guides/gocronlock.md`](./docs/guides/gocronlock.md)

**Cross-cutting**:

- [`docs/use-cases.md`](./docs/use-cases.md) — **12 real-world
  scenarios with copy-paste code**: cron singleton, leader
  election, GC-pause defense, migration runner, per-tenant
  serialization, worker pool, gocron, …
- [`docs/family-comparison.md`](./docs/family-comparison.md) —
  full side-by-side capability matrix and decision matrix
  across the family.
- [`docs/comparison.md`](./docs/comparison.md) — feature matrix
  vs **other** Go locking libraries.
- [`docs/snippets.md`](./docs/snippets.md) — 15 copy-paste recipes.
- [`docs/migration.md`](./docs/migration.md) — line-by-line
  migration from each major Go lock library.
- [`docs/non-goals.md`](./docs/non-goals.md) — what we deliberately
  don't ship and why.
- [`docs/flaws.md`](./docs/flaws.md) — honest limitations.
  **Read before adopting in production.**

**Design**:

- [`docs/design/crash-recovery.md`](./docs/design/crash-recovery.md)
- [`docs/design/fencing-tokens.md`](./docs/design/fencing-tokens.md)
- [`docs/design/observability.md`](./docs/design/observability.md)
- [`docs/design/races.md`](./docs/design/races.md)

## License

Apache-2.0 — see [`LICENSE`](LICENSE).
