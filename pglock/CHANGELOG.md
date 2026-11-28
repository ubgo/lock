# Changelog

All notable changes to this project will be documented in this file.

## [Unreleased]

## [v0.1.3] - 2026-11-28

### Fixed

- A release no longer depends on a context that may have ended. `Release()` runs on its own background context bounded by 5s; `ReleaseContext(ctx)` runs `pg_advisory_unlock` on a context detached from ctx and bounded by 5s, returns the real result when ctx was already done, and stops waiting (the release finishes in the background) if ctx ends mid-release. The `AsLocker` adapter's `Release()` no longer uses the context passed to `Acquire`. Before, such a release failed and fell back to closing the connection, and returned an error although the lock was gone. A failed unlock still closes the connection.
- A Holder never has token 0: if `txid_current()` fails, `Acquire` unlocks and returns the error.
- `Release` reports a lock the session no longer held (`pg_advisory_unlock` returned false) as `ErrLockLost`; it was ignored.

### Added

- `Holder.Lost()` / `Holder.Err()` and `ErrLockLost`: a Holder pings its connection every `WithHealthCheck(d)` (default 10s, 0 turns it off) and closes `Lost` when the session is gone (connection closed, server restarted, `pg_terminate_backend`, a failed or timed-out ping). Before, a holder whose session had ended kept running until `Release` returned an error. Satisfies `github.com/ubgo/lock.LossNotifier`; the `AsLocker` adapter forwards `Lost`, `Err` and `ReleaseContext`.

### Changed

- Each held lock now runs one goroutine and one ping per health-check interval on its connection; `WithHealthCheck(0)` restores the old behaviour.

## [v0.1.2] - 2026-11-28

### Fixed

- A `Release` / `ReleaseContext` whose `pg_advisory_unlock` fails (for example because ctx is already cancelled, as with `WithLock` after the work hit its deadline) now closes the connection, which ends the session and drops the lock. Before, the connection went back to the pool with the lock still held by its session, so the name stayed locked for as long as that connection lived.

### Changed

- Docs: pglock is not reentrant (each Acquire takes its own connection; `TestNotReentrant` covers it), contrary to the earlier "reentrant by default" note below; semaphore mode (`WithMaxConcurrent`, adjacent keys) and the observability options are documented; the `pg_locks` query for a key uses `classid`/`objid`; `MaxConnIdleTime` is no longer suggested for stuck locks (it does not touch a checked-out connection).

## [v0.1.1] - 2026-11-28

### Changed

- Requires `github.com/ubgo/lock` v0.1.1: the module proxy's copy of the root module at v0.1.0 lacks the observability types this module uses, so it did not build outside this repository. No code changes.

## [v0.1.0] - 2026-05-04

### Added

- Initial release.
- Postgres advisory lock via `pg_try_advisory_lock` /
  `pg_advisory_unlock`. Session-tied — Postgres releases the lock
  automatically when the connection closes (process crash, network
  drop, server restart).
- `Holder` owns a dedicated `*pgxpool.Conn`; Release returns it to
  the pool. Crash recovery is automatic with no TTL or Sweep.
- Same Factory + Holder + AsLocker shape as the rest of the
  ubgo/lock-* family.
- `WithKeyOffset` to namespace pglock's keyspace from any other
  pg_advisory_lock users in the same database.
- FNV-1a hashing of string lock names into the int64 key Postgres
  expects.
- Documented the family-wide exception: pglock is reentrant by
  default (Postgres native semantics), unlike the other lock
  modules. See README.

[Unreleased]: https://github.com/ubgo/lock/compare/pglock/v0.1.1...HEAD
[v0.1.1]: https://github.com/ubgo/lock/releases/tag/pglock/v0.1.1
[v0.1.0]: https://github.com/ubgo/lock/pglock/releases/tag/v0.1.0
