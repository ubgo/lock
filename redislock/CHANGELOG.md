# Changelog

All notable changes to this project will be documented in this file.

## [Unreleased]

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
