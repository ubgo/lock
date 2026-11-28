# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [v0.1.3] - 2026-11-28

### Fixed

- Fencing tokens are unique and strictly rising in semaphore mode too: the read-increment-write of `<name>.fence` now runs under an exclusive advisory lock on `<name>.fence.guard`. Before, slot holders acquiring at the same moment could get the same token.
- A Holder never has token 0, and a damaged counter is never reset: if the fence sidecar cannot be read, parsed or written, `Acquire` drops the lock and returns the error. Before, a corrupt sidecar restarted tokens at 1 and an unwritable one gave token 0.

### Changed

- A `<name>.fence.guard` file stays next to each fence sidecar; do not delete it while the name is in use.

## [v0.1.2] - 2026-11-28

### Fixed

- `Release` no longer deletes the lock file. Deleting it after unlocking let a process that had just opened the file lock the old, unlinked inode while the next caller created and locked a new file at the same path, so several holders ran at once under contention (`TestReleaseKeepsMutualExclusion` reproduces it). The empty lock file now stays.

### Changed

- Docs: semaphore mode and fencing tokens are documented as shipped (they were marked planned); flock locks are described as belonging to the open file on every platform (the docs had called macOS/BSD per-process); README lists every option, `Token`, and the error values.

## [v0.1.1] - 2026-11-28

### Changed

- Requires `github.com/ubgo/lock` v0.1.1: the module proxy's copy of the root module at v0.1.0 lacks the observability types this module uses, so it did not build outside this repository. No code changes.

## [v0.1.0] - 2026-05-04

### Added

- Initial release.
- Kernel-fenced advisory lock via `flock(2)` (Unix) / `LockFileEx`
  (Windows). Crash recovery is automatic: the kernel releases the
  lock on process exit (clean or otherwise).
- `Factory` and `Lock` types with the same shape as
  `github.com/ubgo/lock/filelock`. Per-call options override factory
  defaults; same `WithLock(ctx, name, fn, opts...)` helper.
- `AsLocker()` adapter to the shared
  `github.com/ubgo/lock.Locker` interface — write backend-agnostic
  code that swaps between flock, filelock, redislock, etc.
- Cross-platform: tested on linux, darwin, windows.
- Stdlib + `github.com/ubgo/lock` only — no other deps.

[Unreleased]: https://github.com/ubgo/lock/compare/flock/v0.1.1...HEAD
[v0.1.1]: https://github.com/ubgo/lock/releases/tag/flock/v0.1.1
[v0.1.0]: https://github.com/ubgo/lock/flock/releases/tag/v0.1.0
