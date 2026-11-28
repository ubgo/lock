# Design — fencing tokens

> The defense against the "process paused for GC, TTL expired,
> someone else took the lock, original process resumed and tried
> to write" scenario. Every backend in the family that supports
> them surfaces them as `Holder.Token() uint64`.

## The problem

The classic distributed-lock failure scenario, articulated by
[Martin Kleppmann](https://martin.kleppmann.com/2016/02/08/how-to-do-distributed-locking.html):

```
Time
  |
  |  Process A acquires lock — TTL=30s
  |
  |  Process A starts work
  |
  |  Process A is paused (GC, swap, ctrl-Z, ...)
  |
  |  ── 30s later ──
  |
  |  TTL expires; Redis deletes the key
  |
  |  Process B acquires the lock — fresh
  |
  |  Process B writes to S3 / DB / queue with state X
  |
  |  Process A wakes up
  |
  |  Process A doesn't realize TTL expired
  |
  |  Process A writes to S3 / DB / queue with state Y    ← OVERWRITES B
```

Lock libraries can't prevent this on their own. The lock state
moved from "A holds it" to "B holds it" while A was paused, but
A's CPU is unaware. When A resumes, its in-memory belief about
the lock is stale.

## The defense

A fencing token is a **monotonic identifier issued at Acquire
time**. The downstream consumer (S3 / DB / queue) records the
**highest token it has seen** and rejects writes whose token is
less than that.

```mermaid
sequenceDiagram
    autonumber
    participant A as Process A
    participant L as Lock backend
    participant B as Process B
    participant S as Downstream consumer<br/>(S3 / DB / queue)

    A->>L: Acquire("payment-export")
    L-->>A: holder (token=42)
    Note over A: A starts work, then GC pauses ⏸
    Note over L: TTL expires; key gone

    B->>L: Acquire("payment-export")
    L-->>B: holder (token=43)
    B->>S: write(data, token=43)
    Note over S: highest_seen ← 43
    S-->>B: ✅ accepted

    Note over A: A resumes ▶
    A->>S: write(stale_data, token=42)
    Note over S: 42 < highest_seen=43
    S-->>A: ❌ REJECTED
```

A's write is no-op'd at the consumer. Correctness preserved.

## How each backend issues tokens

| Backend | Token source | Monotonicity scope |
|---|---|---|
| `filelock` | Per-name sidecar `<dir>/<name>.fence` (text counter, INCR-via-rename) | Per-name; strict in singleton, best-effort in semaphore |
| `redislock` | Redis `INCR <prefix>:<name>:fence` | Per-name; strict (Redis serializes INCR on a single key) |
| `etcdlock` | etcd revision at which the lock was won (header revision of the TryLock response = create revision of the holder's key) | **Global** — monotonic across the entire etcd cluster |
| `pglock` | `txid_current()` on the holder's session at Acquire; kept only in the `Holder`, stored nowhere else | Per Postgres instance; rises, but not per name and not checkable by another transaction |
| `pgleaselock` | `fence` column of the lease row: +1 on every successful take, kept on Release | Per-name (per slot in semaphore mode); strict; checkable in any transaction (`VerifyTx`) |
| `flock` | Per-name sidecar `<dir>/<name>.fence`, bumped after the kernel lock is taken (same approach as filelock) | Per-name; strict in singleton, best-effort in semaphore |
| `memlock` | Per-name `atomic.Uint64` | Per-name; strict |

## Checking the fence where you write (pgleaselock)

The consumer-side check above needs somewhere to keep "highest token seen". When the protected writes go to the same Postgres as the lock, `pgleaselock` does the check for you: the fence lives in the lease row, and `VerifyTx` locks that row inside your own transaction and compares.

```go
tx, _ := db.BeginTx(ctx, nil)
if err := holder.VerifyTx(ctx, tx); err != nil {
    _ = tx.Rollback() // ErrLockLost: someone took over; ErrLeaseExpired: lease lapsed
    return err
}
// ... writes ...
return tx.Commit()
```

While the transaction is open the row is locked `FOR SHARE`, so a takeover is refused until it ends. A paused holder that wakes after someone else took the lease gets `ErrLockLost` and its writes never commit. A process that has only the key and the token can do the same check with `Factory.VerifyTx(ctx, tx, key, fence)`.

## Strict vs best-effort

**Strict monotonicity**: every successful Acquire returns a token
strictly greater than every previous successful Acquire's token
for the same name. No two Acquires ever return the same token.

**Best-effort monotonicity**: tokens are usually monotonic, but
under contention two near-simultaneous Acquires may see the
same prior fence value and write the same new value, returning
the same token to two holders.

`filelock` and `flock` in semaphore mode (n>1) are best-effort because multiple slots concurrently increment the per-name fence file without atomic synchronization. Singleton mode is strict because only one Acquire is in progress at a time per name (for filelock, as long as no two processes take over the same stale marker at once).

### A token of zero

`filelock`, `flock`, `redislock` and `pglock` take the token in a second step after the lock is won. If that step fails (fence file unwritable, `INCR` or `txid_current()` error), the Holder is still returned and `Token()` is 0: treat 0 as "no fence for this acquire". `memlock`, `pgleaselock` and `etcdlock` never return 0 for a successful Acquire. A redislock counter key lost in Redis (failover, eviction, flush) restarts at 1.

If your downstream consumer uses `>=` (i.e. accepts equal
tokens), best-effort is fine — concurrent writes from two
holders both succeed, which is the semaphore semantics. If your
consumer uses `>` (strictly greater), best-effort can falsely
reject a legitimate concurrent writer.

## etcdlock's global monotonicity

etcd's revision is **monotonic across the entire cluster**, not per-name. This means:

```
holder1, _ := locks.Acquire(ctx, "lock-A")   // token = 4172
holder2, _ := locks.Acquire(ctx, "lock-B")   // token > 4172
holder3, _ := locks.Acquire(ctx, "lock-A")   // token > previous
```

Even though "lock-A" and "lock-B" are different names, their
fence tokens are totally ordered. Useful for downstream
consumers that need to merge writes from multiple resources
into a globally-ordered stream.

This is a stronger guarantee than per-name INCR (Redis) or
per-name sidecar (filelock).

## When fencing matters

You need fencing when:

- **Long-running jobs with tight TTLs.** GC pauses, swap, or
  network partitions can outlast TTL.
- **Critical writes.** Payment processing, financial records,
  anything where a duplicated write is a real cost.
- **Cross-region replication.** Geo-partitions are inherently
  long; lease expiry during partitions is the common case.

You probably don't need fencing when:

- Your work is **idempotent.** A duplicated cron run is wasteful
  but harmless.
- Your **TTL is generous.** If TTL >> max GC pause, fencing is
  defense for a scenario you're already very unlikely to hit.

## Implementing the consumer side

The consumer needs to:

1. Track the **highest token seen** for each protected resource.
2. Reject writes with `token < highest`.

Pseudocode for an S3 wrapper:

```go
type FencedStore struct {
    mu      sync.Mutex
    highest map[string]uint64
    s3      *s3.Client
}

func (s *FencedStore) Put(ctx context.Context, key string, data []byte, fence uint64) error {
    s.mu.Lock()
    defer s.mu.Unlock()

    if h, ok := s.highest[key]; ok && fence < h {
        return fmt.Errorf("fenced: token %d < highest seen %d", fence, h)
    }
    s.highest[key] = fence

    return s.s3.Put(ctx, key, data)
}
```

For real systems, persist `highest` in a database (the same DB
the writes are going to is fine — bundle the fence check and the
write in one transaction). An in-memory map only protects within
one process; if your S3 wrapper has multiple replicas, the fence
state needs to be shared.

## Per-name vs global tokens

Choose your scope:

- **Per-name**: each lock name has its own fence sequence. Simple.
  Sufficient when each protected resource is locked by exactly
  one name.
- **Global**: a single counter across all locks. Useful when
  protected resources span multiple lock names.

`redislock`, `filelock`, `flock`, `memlock` and `pgleaselock` are per-name. `etcdlock` is global. `pglock`'s txid is instance-wide but issued for every transaction, so it orders acquires without being a per-name counter.

## What fencing doesn't solve

- **Idempotency.** If your work has any side effect (sending an
  email, charging a card), fencing prevents the duplicate write
  to your store but not the duplicate side effect. Idempotency
  keys at the side-effect API are the answer.
- **Application-level state.** If your application has its own
  in-memory state that two holders both modified, fencing the
  downstream write doesn't repair the in-memory divergence.

## Roadmap

- Cross-backend interface for fencing (currently only on the
  concrete `*Holder`, not on `lock.Holder`). Extension to
  `lock.Holder.Token()` would let polymorphic consumers use it
  too — at the cost of every backend having to implement.
