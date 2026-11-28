# Changelog

All notable changes to this project will be documented in this file.

## [Unreleased]

## [v0.1.3] - 2026-11-28

### Fixed

- A release no longer depends on a context that may have ended. `Release()` runs on its own background context bounded by 5s; `ReleaseContext(ctx)` (and `Group.ReleaseContext`, `WithLock`) runs the release statement on a context detached from ctx and bounded by 5s, returns the real result when ctx was already done, and stops waiting (the release finishes in the background) if ctx ends mid-release. The `AsLocker` adapter's `Release()` no longer uses the context passed to `Acquire`. Before, such a release failed and the lease stayed held until its TTL.

### Added

- The `AsLocker` adapter forwards `Lost`, `Err` and `ReleaseContext`, so `github.com/ubgo/lock.Lost` and `lock.ReleaseContext` work through it.

### Changed

- Docs: pglock is described as not reentrant in the comparison table; a release with an already-ended context leaves the lease until its TTL.

## [v0.1.2] - 2026-11-28

### Added

- A refused `Acquire` or `AcquireAll` returns a `*LeaseError` (unwrapping to `ErrLocked`) with the held key, its fence, expiry and new `Owner` field, read by the statement that found it held, so a caller can say which resource is busy and until when without an extra `Inspect` round trip that could race with the release.

## [v0.1.1] - 2026-11-28

### Changed

- Requires `github.com/ubgo/lock` v0.1.1: the module proxy's copy of the root module at v0.1.0 lacks the observability types this module uses, so v0.1.0 did not build outside this repository.

## [v0.1.0] - 2026-11-28

### Added

- New module: a Postgres lease kept as a row, on `database/sql` with the application's own `*sql.DB`; the module imports no driver.
- `Migrate` / `Factory.Migrate`: explicit, idempotent table creation, safe to run from many processes at once. `WithTable` sets the table (schema-qualified allowed).
- `Factory.Acquire` / `Lock.Acquire` with a TTL (`WithTTL`, default 30s). The stored fence rises by one on every successful take and never goes back; `Holder.Token()` returns it. Acquire never waits on row locks (`FOR UPDATE SKIP LOCKED`).
- `Holder.Extend`, `Holder.Release` (clears the expiry, keeps the row and its fence), optional auto-renew with `WithRenewInterval`, and `Holder.Lost()` / `Holder.Err()` to learn when the lease is gone.
- `Holder.VerifyTx` and `Factory.VerifyTx` (key + fence): check and hold the fence inside the caller's own `*sql.Tx` (`FOR SHARE`), failing with `ErrLockLost` or `ErrLeaseExpired` (as `*LeaseError`), so the caller's writes commit only while it holds the lease.
- `Factory.AcquireAll`: several leases in one transaction, sorted and de-duplicated, all or nothing; `Group` verifies, extends and releases in the same order.
- Database clock by default, `WithClock` for tests. `WithOwner`, `WithMaxConcurrent` (semaphore), `Factory.Inspect`, `AsLocker`, and the family's observability hooks.

[Unreleased]: https://github.com/ubgo/lock/compare/pgleaselock/v0.1.2...HEAD
[v0.1.2]: https://github.com/ubgo/lock/releases/tag/pgleaselock/v0.1.2
[v0.1.1]: https://github.com/ubgo/lock/releases/tag/pgleaselock/v0.1.1
[v0.1.0]: https://github.com/ubgo/lock/releases/tag/pgleaselock/v0.1.0
