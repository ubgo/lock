# Changelog

All notable changes to this project will be documented in this file.

This is a **monorepo** with multiple Go modules under one Git repository.
Each module is versioned independently with a path-prefixed tag, e.g.
`filelock/v0.2.1` for `github.com/ubgo/lock/filelock`. The root
module (the `Locker` interface) uses a plain `vX.Y.Z` tag.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/);
each module also has its own per-module CHANGELOG.

## [Unreleased]

### Changed

- `pgleaselock` v0.1.7: the lease table's names are checked against the naming convention and already follow it, so nothing is renamed; upgrade tests from v0.1.6 and from a pre-ledger install; requires `contrib/migrate` v0.1.25. See `pgleaselock/CHANGELOG.md`.
- `pgleaselock` v0.1.6: the lease table is declared in its own file, `table_lease.go`, one column per line; layout only, nothing in any database changes. See `pgleaselock/CHANGELOG.md`.
- `pgleaselock`: requires `github.com/ubgo/sqlb` v0.1.10 and `contrib/migrate` v0.1.21, the releases applications on auto mode already use. See `pgleaselock/CHANGELOG.md`.

### Added

- `pgleaselock`: `Contribution` hands the lease table to sqlb's auto mode (`github.com/ubgo/sqlb/contrib/migrate`), so an application that runs one `migrate.Auto` has the lease table on its one ledger; `Migrate` is that same `Auto` call for an application that uses pgleaselock alone, and adopts a table an earlier release made with no change. See `pgleaselock/CHANGELOG.md`.

## [v0.1.2] - 2026-11-28

### Added

- Root module: the release rule, written once on `lock.ReleaseTimeout` (5s): `Release()` never depends on a context, `ReleaseContext(ctx)` bounds the wait but always attempts the release on a detached, bounded context. Optional interfaces `lock.ContextReleaser` and `lock.LossNotifier` (`Lost()` / `Err()`) with helpers `lock.ReleaseContext(ctx, h)`, `lock.Lost(h)` and `lock.LostErr(h)`, so code written against `lock.Holder` can release with a context and learn of a lost lock on every backend that supports it. Backends satisfy the interfaces structurally and do not need this root version.
- `pglock`, `etcdlock`, `redislock`: `Holder.Lost()` / `Holder.Err()` (see each module's CHANGELOG).

### Fixed

- `filelock`: `Release` deletes only its own marker (owner id, checked under a kernel-locked guard file), exactly one caller takes over a stale marker, markers appear complete (hard-link create), and fencing tokens are unique in semaphore mode and never 0. See `filelock/CHANGELOG.md`.
- `flock`: fencing tokens are unique in semaphore mode and never 0.
- `redislock`, `pglock`, `pgleaselock`, `etcdlock`: a release with a context that has already ended (a job that hit its deadline, `WithLock`, `AsLocker`, gocronlock) frees the lock instead of leaving it until its TTL or failing.
- `redislock`: tokens keep rising if the fence counter key is lost (seeded from the server clock), and are never 0.
- `pglock`: tokens are never 0.
- `contrib/gocronlock`: `Unlock(ctx)` passes its ctx to the holder's `ReleaseContext` when it has one (the network backends' adapters), under the release rule; before, it ignored ctx and the adapter released with the context captured at `Lock`.

### Fixed

- `flock`: `Release` no longer deletes the lock file. Deleting it after unlocking let a process that had just opened the file lock the old, unlinked inode while the next caller created and locked a new file at the same path, so two (or more) holders ran at once under contention; a new test reproduces it. Lock files now stay in the directory (one empty file per name and slot).
- `pglock`: a `Release` / `ReleaseContext` whose `pg_advisory_unlock` fails (typically because the context is already cancelled, as with `WithLock` after the work hit its deadline) now closes the connection instead of returning it to the pool. Before, the pooled session kept the advisory lock, so the name stayed locked for as long as that connection lived.
- `etcdlock`: the lease keepalive no longer stops when the context passed to `Acquire` ends. The session was built on that context, so a Holder acquired with a short request or timeout context lost its lock one TTL later while still believing it held it. The lease is now granted with the Acquire context and kept alive until `Release`.
- `memlock`: options passed to `NewFactory` were discarded, so `memlock.NewFactory(memlock.WithMaxConcurrent(n))` silently gave a singleton; they are now the defaults for every call, as in the other backends.

### Changed

- Docs and doc comments now match the code. Every backend has semaphore mode (`WithMaxConcurrent`) and fencing tokens (pages had called them missing or planned for flock, redislock, pglock and etcdlock); every backend except memlock has the observability hooks; pglock is not reentrant (each Acquire uses its own connection; a test now covers it); each backend's concrete methods return their own `ErrLocked` and only `AsLocker()` returns `lock.ErrLocked`; flock locks belong to the open file on every platform; the pg_locks query for a pglock key uses `classid` and `objid`; etcdlock has no fairness (it uses `TryLock`) and its token is the revision at which the lock was won; the gocronlock example passes `AsLocker()`; spans cover Acquire only; a deadline does not make `Acquire` wait; stale references to a `MISSION` document and to `ubgo/locker` are gone; CONTRIBUTING names this repository.

## [v0.1.1] - 2026-11-28

The module proxy's copy of the root module at `v0.1.0` does not contain `observe.go`, so backends that call the observability hooks did not build for consumers outside this repository. `v0.1.1` is the first root version with `MetricsRecorder`, `SpanStarter`, `TraceIDExtractor` and the `Outcome*` constants, and every backend now requires it (`filelock`, `flock`, `redislock`, `pglock`, `etcdlock`, `memlock`, `contrib/gocronlock` at `<dir>/v0.1.1`; `pgleaselock` at `pgleaselock/v0.1.1` and later).

### Added

- New module `github.com/ubgo/lock/pgleaselock` (tags `pgleaselock/v0.1.0`, `v0.1.1`, `v0.1.2`): a Postgres lease kept as a row on `database/sql`, with a stored fence that rises by one per take and never goes back, `VerifyTx` to check and hold the fence inside the caller's own transaction, `AcquireAll` for several leases in sorted order, auto-renew, and an explicit idempotent `Migrate`. It holds no connection between calls and imports no driver. `pglock` is unchanged; the README's "Which Postgres backend" section says when to pick which.
- `pgleaselock` v0.1.2: a refused `Acquire` or `AcquireAll` returns a `*LeaseError` (unwrapping to `ErrLocked`) that names the held key, its fence, expiry and owner, read in the same statement, so a caller can report which resource is busy and until when without an extra, racy `Inspect`.

### Changed

- Docs: `pglock`'s fencing token is described as what it is (`txid_current()` at acquire, stored nowhere) in the README matrix, `docs/family-comparison.md`, `docs/design/fencing-tokens.md`, `docs/flaws.md` and `docs/guides/pglock.md`, which had called it missing or planned.

## [v0.1.0] - 2026-05-04

### Added

- Initial release of the `github.com/ubgo/lock` umbrella module.
- The shared `lock.Locker` / `lock.Holder` / `lock.ErrLocked`
  interface — used across every backend in the family.
- Decision tree, comparison matrix, and end-to-end use cases in
  the root README.
- Cross-cutting docs in `docs/`: `comparison.md`,
  `snippets.md`, `non-goals.md`, `migration.md`.

### Sister modules shipped at the same time

| Module | Tag | Mechanism |
|---|---|---|
| `github.com/ubgo/lock/filelock` | `filelock/v0.1.0` | Marker file with PID + stale window |
| `github.com/ubgo/lock/flock` | `flock/v0.1.0` | flock(2) / LockFileEx |
| `github.com/ubgo/lock/redislock` | `redislock/v0.1.0` | Redis SET NX EX + Lua |
| `github.com/ubgo/lock/pglock` | `pglock/v0.1.0` | Postgres advisory |
| `github.com/ubgo/lock/etcdlock` | `etcdlock/v0.1.0` | etcd lease + concurrency.Mutex |
| `github.com/ubgo/lock/memlock` | `memlock/v0.1.0` | In-memory (tests) |
| `github.com/ubgo/lock/contrib/gocronlock` | `contrib/gocronlock/v0.1.0` | gocron v2 adapter |

[Unreleased]: https://github.com/ubgo/lock/compare/v0.1.1...HEAD
[v0.1.1]: https://github.com/ubgo/lock/releases/tag/v0.1.1
[v0.1.0]: https://github.com/ubgo/lock/releases/tag/v0.1.0
