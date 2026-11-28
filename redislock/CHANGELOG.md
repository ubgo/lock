# Changelog

All notable changes to this project will be documented in this file.

## [Unreleased]

## [v0.1.2] - 2026-11-28

### Fixed

- A release no longer depends on a context that may have ended. `Release()` runs on its own background context bounded by 5s (it used an unbounded `context.Background()`); `ReleaseContext(ctx)` runs the release on a context detached from ctx and bounded by 5s, returns the real result when ctx was already done, and stops waiting (the release finishes in the background) if ctx ends mid-release. The `AsLocker` adapter's `Release()` no longer uses the context passed to `Acquire`. Before, a job that ran until its deadline (`WithLock`, the adapter, gocronlock) failed to release and the key stayed until its TTL.
- Fencing tokens keep rising when the counter key is lost. The token is now `max(counter + 1, server time in microseconds)`, computed in one Lua script on the fence key (Redis Cluster safe). Before, a counter lost to eviction, `FLUSHDB` or a failover restarted at 1.
- A Holder never has token 0: if the fence script fails, `Acquire` deletes its key (value-guarded) and returns the error. Before, a failed `INCR` gave a Holder with token 0.

### Added

- `Holder.Lost()` / `Holder.Err()`: closed when `Extend` finds the lock gone (`github.com/ubgo/lock.LossNotifier`). The `AsLocker` adapter forwards `Lost`, `Err` and `ReleaseContext`.

### Changed

- Tokens now jump to the server clock in microseconds (about 1.8e15) on the first acquire after this version and keep rising from there; code that assumed tokens start at 1 or rise by exactly 1 must not.

### Changed

- Docs: semaphore mode, the observability options and `HolderIdentifier` are documented; there is no built-in auto-renewal (it had been called planned); the fence counter key has no TTL and can reset if Redis loses it; a release with an already-cancelled context leaves the key until its TTL.

## [v0.1.1] - 2026-11-28

### Changed

- Requires `github.com/ubgo/lock` v0.1.1: the module proxy's copy of the root module at v0.1.0 lacks the observability types this module uses, so it did not build outside this repository. No code changes.

## [v0.1.0] - 2026-05-04

### Added

- Initial release.
- Redis-backed distributed advisory lock via SET key value NX EX <ttl>.
  Atomic acquisition; TTL handles crash recovery automatically.
- Lua-guarded Release: deletes the key only if the value still
  matches our holder, preventing a delayed Release from blowing away
  a successor's lock.
- `Holder.Extend(ctx)` for long-running jobs that need to renew
  the TTL.
- Fencing tokens via Redis `INCR` on a sibling key — monotonic
  per lock name.
- Same Factory + Holder + AsLocker shape as the rest of the
  ubgo/lock-* family.
- `ErrLockLost` error returned when a Release / Extend finds the
  key no longer holds our value.
- Tests run against
  [miniredis](https://github.com/alicebob/miniredis), so no real
  Redis is needed in CI.

[Unreleased]: https://github.com/ubgo/lock/compare/redislock/v0.1.1...HEAD
[v0.1.1]: https://github.com/ubgo/lock/releases/tag/redislock/v0.1.1
[v0.1.0]: https://github.com/ubgo/lock/redislock/releases/tag/v0.1.0
