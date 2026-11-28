# Changelog

All notable changes to this project will be documented in this file.

## [Unreleased]

### Added

- New module: a Postgres lease kept as a row, on `database/sql` with the application's own `*sql.DB`; the module imports no driver.
- `Migrate` / `Factory.Migrate`: explicit, idempotent table creation, safe to run from many processes at once. `WithTable` sets the table (schema-qualified allowed).
- `Factory.Acquire` / `Lock.Acquire` with a TTL (`WithTTL`, default 30s). The stored fence rises by one on every successful take and never goes back; `Holder.Token()` returns it. Acquire never waits on row locks (`FOR UPDATE SKIP LOCKED`).
- `Holder.Extend`, `Holder.Release` (clears the expiry, keeps the row and its fence), optional auto-renew with `WithRenewInterval`, and `Holder.Lost()` / `Holder.Err()` to learn when the lease is gone.
- `Holder.VerifyTx` and `Factory.VerifyTx` (key + fence): check and hold the fence inside the caller's own `*sql.Tx` (`FOR SHARE`), failing with `ErrLockLost` or `ErrLeaseExpired` (as `*LeaseError`), so the caller's writes commit only while it holds the lease.
- `Factory.AcquireAll`: several leases in one transaction, sorted and de-duplicated, all or nothing; `Group` verifies, extends and releases in the same order.
- A refused `Acquire` or `AcquireAll` returns a `*LeaseError` (unwrapping to `ErrLocked`) with the held key, its fence, expiry and new `Owner` field, read by the statement that found it held, so a caller can say which resource is busy and until when without an extra `Inspect` round trip that could race with the release.
- Database clock by default, `WithClock` for tests. `WithOwner`, `WithMaxConcurrent` (semaphore), `Factory.Inspect`, `AsLocker`, and the family's observability hooks.

[Unreleased]: https://github.com/ubgo/lock/commits/main/pgleaselock
