# Design — race conditions across the family

> What can go wrong in each backend, in detail. Read this if you're
> reviewing for correctness, debugging a weird bug, or trying to
> decide whether the family is right for your workload.

## TOCTOU (time-of-check-to-time-of-use)

The classic two-step lock pattern is:

```go
if !lock.IsLocked() {     // CHECK
    lock.Take()           // USE
}
```

Two processes hit `IsLocked()` in the same nanosecond, both see
"not locked," both call `Take()`, both succeed. Both think they're
the singleton.

**The family deliberately doesn't expose `IsLocked()`** — it
collapses to a single atomic call:

- `filelock`: the marker is written to a temp file and hard-linked into place (`link(2)` fails if the marker exists) → either you win or you see ErrLocked. No check-then-take. Replacing an existing (stale) marker is a check-then-act, so it runs under the marker's guard lock (see "filelock: takeover, release and the guard" below).
- `flock`: a non-blocking `flock(2)` / `LockFileEx` on the lock file.
- `redislock`: atomic `SET NX EX` in one round-trip.
- `pglock`: `pg_try_advisory_lock()` is atomic.
- `etcdlock`: `concurrency.Mutex.TryLock` is atomic.

If you've migrated from a library that has `IsLocked()`, the
porting guide is in [`docs/migration.md`](../migration.md).

## NFS / shared filesystem races

filelock's guarantees rest on three things the filesystem must give every participant: an atomic exclusive create (`link(2)`, or `O_CREATE|O_EXCL` where hard links are missing), an atomic `rename(2)` that replaces the target, and advisory locks (`flock(2)` / `LockFileEx`, used for the `.guard` files) that every process sees. Local filesystems (ext4, xfs, btrfs, APFS, NTFS) give all three.

Network filesystems do not reliably give them together:

- `O_CREATE|O_EXCL` is not atomic on NFSv2/v3 with some server configurations; `link(2)` is the classic NFS-safe exclusive create, but its reply can be lost and retried, so a client may see EEXIST for its own link.
- Linux NFS clients emulate `flock(2)` with byte-range (`fcntl`) locks coordinated through NLM / NFSv4, so guard locks may work across clients there; this is not tested here. macOS and BSD NFS clients keep `flock(2)` local to the client, so two hosts would each hold the guard.
- SMB shares do their own thing for locks and hard links.

**Recommendation**: don't use `filelock` or `flock` on NFS / SMB. Use a distributed backend (`redislock`, `pglock`, `pgleaselock`, `etcdlock`). filelock's `StaleStrategyTimeOnly` skips the PID probe (host-local and meaningless on a shared filesystem), but it does not make the guard locks work across hosts.

## filelock: takeover, release and the guard

Every marker carries a random 128-bit `owner` id written by the acquire that created it, and has a guard file next to it (`<name>.lock.guard`, `<name>.<slot>.lock.guard`). Three steps read a marker and then act on it; all three hold an exclusive advisory kernel lock on the guard while they do:

- **Stale takeover**: read the marker, judge it stale, rename a fresh marker over it. Of many callers that find the same stale marker at once, the first to get the guard replaces it; the others get the guard afterwards, read the winner's fresh marker and return `ErrLocked`. Exactly one wins, across goroutines and processes (both are tested).
- **Release**: read the marker, delete it only if its `owner` is this Holder's. A Holder whose marker was taken over (a stale window shorter than its run) finds another owner, leaves the file alone and returns `ErrLockLost`.
- **Sweep**: read the marker, judge it stale, delete it.

An existing marker changes only under its guard, so what was judged is exactly what is replaced or deleted. Creating a marker where none exists needs no guard. The guard is held for a few system calls; the kernel drops it if the process dies, so a crash never leaves it held. Waits for a busy guard are bounded (Acquire by its ctx, Release by 5s). Guard files stay on disk: deleting one while it is in use would let two processes lock two different files at the same path, exactly as for flock lock files. Do not delete `*.guard` files of names in use.

All processes sharing a directory must run a filelock version with the guard: an older version takes over and deletes markers without it.

## PID reuse

The kernel recycles PID numbers. After process A (PID 12345)
crashes:

```
T+0:    PID 12345 = process A (the lock holder)
T+5s:   PID 12345 process A crashes
T+30s:  PID 12345 = process B (unrelated, just spawned)
T+31s:  Acquire reads marker; pid=12345; probes "alive" via kill(0)
        → false conclusion: lock is held by the holder
        → ErrLocked, even though the original holder is gone
```

**Mitigation**: `filelock` stores `pid_start` (the kernel's
recorded process-start-time) in the marker. On takeover we
re-read PID 12345's current start time and compare. Mismatch →
PID was reused → take over.

Currently implemented for **Linux only** via `/proc/<pid>/stat`
field 22. macOS / Windows return zero start time, which the
probe interprets as "can't check; trust the alive answer." On
those platforms, PID reuse can cause spurious ErrLocked. The
`WithStaleAfter` time fallback eventually clears it.

## Sweep races

`Factory.Sweep(ctx)` walks `<dir>/*.lock` and removes stale markers. It reads, judges and removes each marker under that marker's guard (see above), so a takeover cannot rename a fresh marker into place between Sweep's check and its delete. A marker whose guard stays busy past ctx is skipped and picked up by the next Sweep. Guard files and fence sidecars are never removed.

## Redis SET-NX failover races

If the Redis primary dies between `SET NX EX` returning success
and the replication of that write to the replica:

```
T+0:    Process A: SET key value NX EX 30 → OK on primary
T+0.001: Primary dies before replicating to replica
T+0.005: Replica promoted to new primary; doesn't have key
T+0.010: Process B: SET key value NX EX 30 → OK on new primary
        → A AND B both think they hold the lock
```

This is fundamental to async-replicated Redis (AP).
`go-redsync/redsync`'s Redlock algorithm tries to mitigate by
requiring a quorum across N independent primaries; we
deliberately don't (see [`non-goals.md`](../non-goals.md)).

**Mitigation**: fencing tokens. Even if A and B both believe
they hold the lock, only one of their writes succeeds at the
fencing-aware downstream consumer.

## Etcd lease races

If your process is partitioned from etcd long enough for the
lease to expire:

```
T+0:     Acquire — lease 0xABCD with TTL=30s
T+5:     Network partition cuts client off from etcd
T+35:    Lease expires; etcd deletes the lock key
T+40:    Process B acquires — fresh lease
T+60:    Network heals; client A reconnects
         → Client A still believes it holds the lock
         → Any write A performs is unprotected
```

Stronger than the Redis case (Raft prevents flapping during the
partition), but not eliminated. **Mitigation**: fencing tokens
via `mod_revision`. A's writes use the OLD mod_revision, B's
use a NEW one; downstream rejects A.

## Postgres connection-drop races

Similar to etcd's lease-expiry race, but Postgres-flavoured:

```
T+0:     Acquire — pg_try_advisory_lock(K) → true
T+5:     TCP connection silently dies (carrier dropped)
T+35:    TCP keepalive detects death; Postgres releases the
         advisory lock (session ended)
T+40:    Process B acquires K
T+60:    Process A's code keeps running, thinks it holds the lock
```

Postgres releases the lock when the SESSION ends. A's local
view is stale until A's code happens to run a query that
returns an error.

**Mitigation**: pglock's Holder pings its session every `WithHealthCheck` interval (default 10s) and closes `Holder.Lost()` when the ping fails or the connection is closed, so A can stop at the next check; a shorter `tcp_keepalives_idle` makes dead connections fail faster. pglock's `Holder.Token()` (`txid_current()` at Acquire) is stored nowhere, so it cannot be checked by the database for you; `pgleaselock` stores its fence in a row and checks it inside your transaction (`VerifyTx`).

## flock: the lock belongs to the open file

`flock(2)` locks belong to the open file description on Linux, macOS and the BSDs alike, and `LockFileEx` locks belong to the handle on Windows. `ubgo/lock/flock` opens the file on every Acquire, so two Acquires in one process conflict just like two processes:

```go
fd1 := openFD()
fd2 := openFD()  // same file, opened again
flock(fd1, LOCK_EX|LOCK_NB)  // succeeds
flock(fd2, LOCK_EX|LOCK_NB)  // FAILS with EWOULDBLOCK — same process too
```

(POSIX `fcntl` record locks are the per-process kind; flock does not use them.)

## flock: deleting the lock file breaks the lock

If a lock file is deleted while processes use it, one process can hold a lock on the old, now nameless file while another creates a new file at the same path and locks that one: two holders. Versions up to flock v0.1.1 deleted the file in `Release` and could hit this under contention; `Release` now keeps the file. Do not delete lock files of names in use.

## sync.Mutex vs lock.Locker

`sync.Mutex` and `sync/atomic` work within a single Go process.
`lock.Locker` is for cross-process coordination. They're not
substitutes:

- Goroutines in the same process → `sync.Mutex`.
- Multiple processes on the same host → `flock` or `filelock`.
- Multiple hosts → `redislock`, `pglock`, or `etcdlock`.

A common mistake: using `lock.Locker` to coordinate goroutines
within one process. The library will work, but it's ~1000× slower
than `sync.Mutex` and adds infra dependencies for no benefit.

## "Lost lock" races (general distributed pattern)

Across all distributed backends — `redislock`, `etcdlock`,
`pglock` — there's a window between "lock state on the server
changes" and "client realizes it." During that window, the
client thinks it holds the lock when it doesn't.

The library can't close this window — only the consumer of the
write can. **Use fencing tokens** if your work has any
correctness sensitivity. Without downstream fencing, no
distributed lock library can give you transactional
all-or-nothing semantics.

This is the central insight of Kleppmann's
"How to do distributed locking" critique. It's not a flaw of
this family or any specific implementation — it's a property
of distributed systems.

## Closing thought

If you're paranoid about races, the conservative stack is:

1. `etcdlock` for the lock (Raft is the strongest CP we can give
   you).
2. Fencing tokens via `Holder.Token()` (mod_revision).
3. Downstream consumer that rejects writes with stale tokens.

This combination makes the lock library's failure modes
(partitions, lease expiry, GC pauses) into consumer-side no-ops
rather than corruption. Anything less than this stack inherits
the trade-offs of the layer you skipped.

For 95% of cron-singleton / queue-dedup workloads, the
trade-offs are fine and you don't need the conservative stack.
We document them so you can make an informed choice.
