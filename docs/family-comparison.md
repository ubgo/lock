# Within-family comparison

Side-by-side comparison of every backend in `ubgo/lock`. If
[`comparison.md`](./comparison.md) tells you why to pick the family
over other libraries, this page tells you which backend within the
family fits your situation.

## Capability matrix

| Capability | filelock | flock | memlock | redislock | pglock | pgleaselock | etcdlock |
|---|---|---|---|---|---|---|---|
| **Scope** | single host | single host | single process | multi-host | multi-host | multi-host | multi-host |
| **Crash recovery** | PID probe + stale window + Sweep | Kernel — instant | n/a (process dies = state gone) | TTL expiry | Session disconnect | TTL expiry | Lease expiry |
| **Recovery latency** | instant (probe) or up to stale window | **immediate** | n/a | up to TTL | **immediate** | up to TTL | up to TTL |
| **Need extra infra** | none (filesystem) | none (filesystem) | none | Redis | Postgres | Postgres (one table, `Migrate`) | etcd cluster |
| **Cross-platform** | linux/macos/windows | linux/macos/bsd/windows | all | all | all | all | all |
| **NFS / shared FS safe** | ❌ not supported (needs atomic link/rename and advisory locks every client sees) | ⚠️ depends on NFS version | n/a | yes | yes | yes | yes |
| **Strong consistency (CP)** | local-fs only | local-fs only | n/a | ❌ AP | ✅ single primary | ✅ single primary | ✅ Raft |
| **TTL to tune** | optional (`WithStaleAfter`) | none | none | yes | none | yes | yes |
| **Auto-renewal needed** | no | no | no | yes (long jobs) | no | yes (long jobs; built in: `WithRenewInterval`) | no (auto-keepalive) |
| **Wait/block** | ❌ non-blocking | ❌ non-blocking | ❌ non-blocking | ❌ non-blocking | ❌ non-blocking | ❌ non-blocking (`SKIP LOCKED`) | ❌ non-blocking (TryLock) |
| **Reentrant** | ❌ | ❌ | ❌ | ❌ | ❌ (one session per Acquire) | ❌ | ❌ |
| **Fencing tokens** | ✅ per-name sidecar | ✅ per-name sidecar | ✅ per-name atomic | ✅ per-name counter, floored at the server clock (µs) | ✅ txid at acquire (not stored) | ✅ **per-name, stored in the row** | ✅ **etcd revision at acquire (global)** |
| **Token scope** | per-name | per-name | per-name | per-name | per-Postgres-instance | per-name (per slot in semaphore mode) | **global cluster** |
| **Token strict monotonic** | ✅ (bumped under a guard lock, also in semaphore mode) | ✅ (same) | ✅ | ✅ (keeps rising if the counter key is lost, unless the server clock goes back) | ✅ | ✅ (+1 per take, never goes back) | ✅ |
| **Semaphore (N holders)** | ✅ `WithMaxConcurrent` | ✅ `WithMaxConcurrent` | ✅ `WithMaxConcurrent` | ✅ `WithMaxConcurrent` | ✅ `WithMaxConcurrent` | ✅ `WithMaxConcurrent` | ✅ `WithMaxConcurrent` |
| **Sweep / cleanup** | ✅ `Factory.Sweep` | n/a (kernel) | n/a | n/a (TTL) | n/a (session) | n/a (TTL; rows kept to keep the fence) | n/a (lease) |
| **Operator-readable** | ✅ rich marker fields | ❌ empty file | n/a | `redis-cli GET <key>` | `pg_locks` view | `SELECT` the lease table, `Factory.Inspect` | `etcdctl get <key>` |
| **TraceID propagation** | ✅ marker debug field | ✅ slog field | n/a | ✅ embedded in SET value | ✅ via `application_name` | ✅ in `owner` column | ✅ in lock key value |
| **Observability hooks (slog/Prom/OTel)** | ✅ `WithLogger`/`WithMetrics`/`WithSpanStarter` | ✅ same | n/a | ✅ same | ✅ same | ✅ same | ✅ same |
| **gocron compatibility** | ✅ via `contrib/gocronlock` | ✅ same | ✅ same | ✅ same | ✅ same | ✅ same | ✅ same |
| **`lock.Locker` interface** | ✅ `AsLocker()` | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ |
| **Lost-lock signal (`Lost()` / `Err()`)** | ❌ (`Release` returns `ErrLockLost`) | n/a | n/a | ✅ when `Extend` finds it gone | ✅ session health check (`WithHealthCheck`, 10s) | ✅ when `Extend` / renew / `VerifyTx` find it gone | ✅ session `Done()` |
| **Fence check inside your own transaction** | ❌ | ❌ | ❌ | ❌ | ❌ | ✅ `VerifyTx` | ❌ |
| **Holds a connection while locked** | n/a | n/a | n/a | ❌ | ✅ one per lock | ❌ (pooler-safe) | ❌ (lease keepalive stream) |
| **Several locks in one call** | ❌ | ❌ | ❌ | ❌ | ❌ | ✅ `AcquireAll` (sorted) | ❌ |
| **Module size (transitive deps)** | small (1) | small (1) | tiny (1) | medium (~5) | medium (~7) | tiny (1; you bring the driver) | **large (~50)** |
| **License** | Apache-2.0 | Apache-2.0 | Apache-2.0 | Apache-2.0 | Apache-2.0 | Apache-2.0 | Apache-2.0 |

Legend: ✅ supported · ❌ not supported · ⚠️ caveats · n/a not applicable

## API surface — what's the same, what differs

### What's identical across every backend

```go
// Construction:
locks := <backend>.NewFactory(<deps>, <options>...)

// Acquire:
holder, err := locks.Acquire(ctx, "name", <opts>...)

// WithLock helper:
err := locks.WithLock(ctx, "name", func(ctx context.Context) error {
    return doWork(ctx)
}, <opts>...)

// Release:
holder.Release()

// Standalone Lock:
fl := <backend>.New(<deps>, "name", <opts>...)
holder, err := fl.Acquire(ctx)

// Backend-agnostic:
var l lock.Locker = locks.AsLocker()
```

The only differences across backends are:

1. **What `<deps>` you pass** — `filelock`/`flock`/`memlock`: nothing. `redislock`: a go-redis v9 client (`*redis.Client`, `*redis.ClusterClient`). `pglock`: `*pgxpool.Pool`. `pgleaselock`: `*sql.DB`. `etcdlock`: `*clientv3.Client`.
2. **Which options exist** — every backend has `WithMaxConcurrent`, and every backend except memlock has the observability hooks (`WithLogger`, `WithMetrics`, `WithSpanStarter`, `WithTraceIDExtractor`). On top: `filelock` and `flock` have `WithDir`, and filelock adds `WithStaleAfter` / `WithStaleStrategy`; `redislock` has `WithTTL` + `WithKeyPrefix`; `pglock` has `WithKeyOffset` and `WithHealthCheck`; `pgleaselock` has `WithTTL`, `WithRenewInterval`, `WithTable`, `WithOwner`, `WithClock`; `etcdlock` has `WithTTL` + `WithKeyPrefix`. `memlock` has only `WithMaxConcurrent`.
3. **Backend-specific holder methods** — `redislock.Holder` and `pgleaselock.Holder` have `Extend(ctx)`; `pgleaselock.Holder` also has `VerifyTx`; `redislock`, `pglock`, `pgleaselock` and `etcdlock` holders have `ReleaseContext(ctx)` and `Lost()` / `Err()` (the root's `lock.ContextReleaser` and `lock.LossNotifier`, which their `AsLocker` adapters forward too); `etcdlock.Holder.Token()` returns the etcd revision and `LeaseID()` its lease, etc.
4. **`memlock` has no `New` / `Lock` type** and no standalone `WithLock`: only the `Factory` form.
5. **The error value** — each package's `ErrLocked` is its own; only `AsLocker()` returns `lock.ErrLocked`.

### Same code, different backends

The same business logic with different backends. Note the
`<backend>` is the only part that changes:

```go
// filelock
locks := filelock.NewFactory(filelock.WithDir("/var/run/myservice"))
err := locks.WithLock(ctx, "nightly-import", runImport)

// flock
locks := flock.NewFactory(flock.WithDir("/var/run/myservice"))
err := locks.WithLock(ctx, "nightly-import", runImport)

// memlock
locks := memlock.NewFactory()
err := locks.WithLock(ctx, "nightly-import", runImport)

// redislock
locks := redislock.NewFactory(rdb, redislock.WithTTL(10*time.Minute))
err := locks.WithLock(ctx, "nightly-import", runImport)

// pglock
locks := pglock.NewFactory(pool)
err := locks.WithLock(ctx, "nightly-import", runImport)

// pgleaselock
locks := pgleaselock.NewFactory(db, pgleaselock.WithTTL(10*time.Minute))
err := locks.WithLock(ctx, "nightly-import", runImport)

// etcdlock
locks := etcdlock.NewFactory(cli, etcdlock.WithTTL(60*time.Second))
err := locks.WithLock(ctx, "nightly-import", runImport)
```

**The check after `WithLock` is identical too**:

```go
if errors.Is(err, <backend>.ErrLocked) {
    return nil // skip
}
return err
```

If you write your service against `lock.Locker` and `lock.ErrLocked`,
**you swap backends with one line** — the wiring at startup. Business
code doesn't change.

## Decision matrix — which backend for which constraint?

Read the rows like a checklist. If a row matches your situation, the
✅ columns are good fits.

| Constraint | filelock | flock | memlock | redislock | pglock | pgleaselock | etcdlock |
|---|---|---|---|---|---|---|---|
| Single host, no infra | ✅ | ✅ | — | ❌ | ❌ | ❌ | ❌ |
| Multi-host | ❌ | ❌ | ❌ | ✅ | ✅ | ✅ | ✅ |
| You already run Redis | maybe | maybe | — | ✅✅ | maybe | maybe | maybe |
| You already run Postgres | maybe | maybe | — | maybe | ✅✅ | ✅✅ | maybe |
| You already run etcd | maybe | maybe | — | maybe | maybe | maybe | ✅✅ |
| Strong consistency (CP) required | n/a | n/a | n/a | ❌ | ✅ | ✅ | ✅✅ |
| Operator inspection of lock state needed | ✅✅ | ❌ | ❌ | ✅ (via redis-cli) | ✅ (via pg_locks) | ✅ (SELECT the table) | ✅ (via etcdctl) |
| Need fencing tokens NOW | ✅ | ✅ | ✅ | ✅ | ⚠️ txid at acquire, not stored | ✅✅ stored, checkable in your tx | ✅✅ globally monotonic |
| Need semaphore (N holders) | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ |
| Heavy dep tree is a problem | ✅ tiny | ✅ tiny | ✅ tiny | medium | medium | ✅ tiny (no driver) | ❌ ~50 deps |
| Long-running jobs (hours) | ✅ no TTL needed | ✅ no TTL needed | ✅ | ⚠️ tune TTL + Extend | ✅✅ no TTL needed | ✅ auto-renew, survives reconnects | ✅ keepalive until Release (TTL bounds crash recovery) |
| Cron crashes mid-run frequently | ✅ Sweep cleans up | ✅ kernel cleans up | n/a | ✅ TTL expiry | ✅ session releases | ✅ TTL expiry | ✅ lease expires |
| Tests need to run without infra | flaky on shared CI | flaky on shared CI | ✅✅ drop-in | ⚠️ needs Redis (or miniredis) | ❌ needs Postgres | ❌ needs Postgres | ❌ needs etcd |
| Pooler in transaction mode / `database/sql` | n/a | n/a | n/a | n/a | ❌ | ✅✅ | n/a |
| Writes must commit only while the lock is held | ❌ | ❌ | ❌ | ❌ | ❌ | ✅✅ `VerifyTx` | ❌ |

## Performance characteristics

Order of magnitude latencies for `Acquire`. All are single-digit ms
or less except where noted.

| Backend | Local Acquire | Cross-host Acquire |
|---|---|---|
| `memlock` | ~µs | n/a |
| `filelock` | ~ms (filesystem ops) | n/a |
| `flock` | ~ms (filesystem ops + syscall) | n/a |
| `pglock` | ~ms (one DB round-trip) | ~10ms |
| `pgleaselock` | ~ms (one DB round-trip) | ~10ms |
| `redislock` | ~ms (one Redis round-trip) | ~5ms |
| `etcdlock` | ~ms (one Raft round-trip in best case) | ~10–20ms |

Locks are coordination, not throughput primitives. If you're
acquiring at >10K/sec the lock is probably the wrong tool — use a
queue, partition the workload, or rethink the contention point.

## Failure-mode comparison

What happens if X fails?

| Failure | filelock | flock | memlock | redislock | pglock | pgleaselock | etcdlock |
|---|---|---|---|---|---|---|---|
| Holder process killed (SIGKILL) | PID probe / Sweep reclaims | Kernel releases | n/a | TTL expires | Session releases | TTL expires | Lease expires |
| Holder OOM | same as SIGKILL | same | n/a | same | same | same | same |
| Holder GC pauses past TTL | n/a (no TTL by default) | n/a | n/a | **lock lost** (mitigation: Extend + fencing) | n/a | **lock lost**; stale writes refused by `VerifyTx` | **lock lost** if pause > TTL (mitigation: fencing) |
| Network partition (holder ↔ backend) | n/a | n/a | n/a | TTL expires; both sides may believe they hold | TCP keepalive eventually drops session; the health-check ping closes `Lost()` | TTL expires; the old holder's `VerifyTx`/`Extend` fail once it reconnects | Lease expires; both may believe |
| Backend primary dies (failover) | n/a | n/a | n/a | **AP — may lose lock state** | advisory locks are not replicated: every lock is gone on the new primary; holders learn it from `Lost()` at the next health check (the old session is gone) | rows survive if replicated synchronously | Raft elects new leader, no loss |
| Filesystem read-only / full | acquire fails | acquire fails | n/a | n/a | n/a | n/a | n/a |
| Database connection pool exhausted | n/a | n/a | n/a | n/a | acquire waits for a free connection until ctx ends (each held lock pins one) | acquire waits for a free connection (held locks use none) | n/a |
| Etcd quorum lost | n/a | n/a | n/a | n/a | n/a | n/a | acquire fails |

## Summary one-liners

- **`filelock`** — best single-host backend if you want operator visibility and rich features.
- **`flock`** — best single-host backend if you want kernel-fenced crash safety with minimal API.
- **`memlock`** — required for unit tests; never use in production.
- **`redislock`** — best when you have Redis and tolerate AP semantics.
- **`pglock`** — simplest distributed lock if you have Postgres.
- **`pgleaselock`** — Postgres lease with a stored fence your own transactions can check; pooler-safe, `database/sql`.
- **`etcdlock`** — strongest consistency, globally-monotonic fencing, but heaviest deps.

For the cross-family comparison (vs `gofrs/flock`, `bsm/redislock`,
`redsync`, etc.), see [`comparison.md`](./comparison.md).
