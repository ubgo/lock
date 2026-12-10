# Changelog

All notable changes to this project will be documented in this file.

## [Unreleased]

## [v0.1.7] - 2026-12-10

### Changed

- Requires `github.com/ubgo/sqlb/contrib/migrate` v0.1.25 and `github.com/ubgo/sqlb` v0.1.11 (from v0.1.21 and v0.1.10), the versions an application that also uses ubgo/auth v0.1.25 builds with, so this module's tests run on what applications get. No change to the lease table, the API or behaviour.

### Added

- The lease table's names are checked against the ones entgo.io/ent gives it, so an application that later describes its database with ent renames nothing. They already match: the table `ubgo_lock_leases` is ent's table for the type `UbgoLockLease`, and its key, fence check and (Postgres 18) NOT NULL constraints are the names Postgres gives what ent writes unnamed. Measured with ent v0.14.6's own migrate engine on Postgres 17 and 18; rules and their ent source lines in [docs/design/ent-naming.md](../docs/design/ent-naming.md). **No table, index or constraint is renamed and nothing in your database changes.**
- `TestEntNames` pins those names on a fresh install (default, custom and schema-qualified tables).
- Upgrade tests: `TestUpgrade_AReleasedDatabaseIsAFreshInstall` loads a database v0.1.6 migrated and used (`testdata/upgrade/postgres.sql`, made by `testdata/upgrade/gen.sh`) and `TestUpgrade_ALegacyInstallIsAFreshInstall` tables a release up to v0.1.3 made, runs this release's `Migrate`, and requires every lease row intact, no ledger row written and the catalogue of a fresh install line for line; a released lease's next take continues its fence. The same upgrades dumped with `pg_dump --schema-only` are byte-identical to a fresh install on Postgres 17 and 18.
- The `test pgleaselock` workflow runs on Postgres 16, 17 and 18.

## [v0.1.6] - 2026-12-10

### Changed

- Source layout only: the lease table is declared in its own file, `table_lease.go`, with a comment saying what one row is, one column per line with its type, nullability and default written on that line, then its primary key and its fence check, each with a comment on what it serves. Nothing reaches the database differently: a fresh database's `pg_dump --schema-only` (default table, `WithTable("custom_leases")` and `WithTable("app.Leases")`) and its ledger rows, checksums included, are byte-identical before and after on Postgres 17 and 18; `Generation` stays 1 and `testdata/generations.txt` is unchanged.

### Added

- `TestSimulation`: a seeded, replayable simulation test (acquire, extend, release, fenced writes, crashes and clock jumps by several workers) that checks every result and the lease row against a model after each step. It catches takeover before expiry, an Extend or Release that ignores the fence, a VerifyTx that does not lock the row, a fence that does not rise, and an Extend that revives an expired lease.

## [v0.1.5] - 2026-12-09

### Changed

- Requires `github.com/ubgo/sqlb` v0.1.10 and `github.com/ubgo/sqlb/contrib/migrate` v0.1.21 (from v0.1.9 and v0.1.13), the releases an application on sqlb's auto mode already builds with, so this module's own tests run on the versions applications get. It brings contrib/migrate's fixes since v0.1.13 to `Migrate`, among them a validation refusal that wraps the builder error it names, so `errors.Is` finds it. No change to the lease table, the API or behaviour.

## [v0.1.4] - 2026-12-06

### Added

- `Contribution` and `Factory.Contribution`: the lease table as a `github.com/ubgo/sqlb/contrib/migrate` contribution, owner `ubgo/lock/pgleaselock` (`@<table>` appended for a table set with `WithTable`), generation 1. An application on sqlb's auto mode passes it in its one `migrate.Auto` call, so the lease table is on the application's one ledger and a later change to it is a declared change, not a hand-written one.
- `Owner` and `Generation` constants.

### Changed

- `Migrate` and `Factory.Migrate` run `migrate.Auto` over that contribution instead of their own `CREATE TABLE IF NOT EXISTS`. Still one call, safe from many processes at once; each run records itself in the ledger table `sqlb_migrations` under that ledger's lock, in the lease table's schema for a schema-qualified `WithTable` (so the role needs `CREATE` on that schema only) and else in the `search_path` schema. A table an earlier release made, under any name `WithTable` accepts (upper case and schema-qualified included), is adopted as it is, with no change and one ledger row. The module now requires `github.com/ubgo/sqlb` v0.1.9 and `github.com/ubgo/sqlb/contrib/migrate` v0.1.13, which have no third-party dependencies.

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
