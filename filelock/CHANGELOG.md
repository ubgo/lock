# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [v0.1.2] - 2026-11-28

### Fixed

- `Release` no longer deletes another holder's marker. Each marker now carries a random `owner=` id, and `Release` deletes it only if it is still its own; otherwise it leaves the file alone and returns the new `ErrLockLost`. Before, a holder whose marker had been taken over as stale (a stale window shorter than its run) deleted the new holder's marker on release, and a third caller could acquire while the second still ran.
- A stale marker is taken over by exactly one caller. Reading the marker, judging it stale and replacing it now run under a guard: an advisory kernel lock (`flock(2)` / `LockFileEx`) on `<marker>.guard`, held for a few system calls and dropped by the kernel if the process dies. Before, several processes that found the same stale marker at once each renamed their own marker into place and all ran (reproduced with goroutines and with separate processes). `Release` and `Sweep` take the same guard, so the ownership or staleness check and the delete cannot interleave with a takeover; Sweep's double read is gone.
- Markers appear complete: the marker is written to a temp file and hard-linked into place (`link(2)` fails if the marker exists), so a reader never sees an empty or half-written marker and cannot misjudge one as stale. Filesystems without hard links fall back to the previous exclusive create.
- Fencing tokens are unique and strictly rising in semaphore mode too: the read-increment-write of `<name>.fence` runs under `<name>.fence.guard`. Before, slot holders acquiring at the same moment could get the same token.
- A Holder never has token 0, and a damaged counter is never reset: if the fence sidecar cannot be read, parsed or written, `Acquire` removes its marker and returns the error. Before, a corrupt sidecar restarted tokens at 1 (handing out tokens a downstream had already seen) and an unwritable one gave token 0.

### Changed

- `Release` returns `ErrLockLost` when the marker is gone (it returned nil), and it waits at most 5s for the marker's guard.
- `<name>.lock.guard`, `<name>.<slot>.lock.guard` and `<name>.fence.guard` files stay in the lock directory; do not delete them while the names are in use. Every process sharing a directory must run this version: older versions do not take the guard.

### Changed

- Doc comments: references to a `MISSION` document that is not in this repository now point to `docs/`; `flock` and `Sweep` are no longer called planned; Sweep is not logged or traced.

## [v0.1.1] - 2026-11-28

### Changed

- Requires `github.com/ubgo/lock` v0.1.1: the module proxy's copy of the root module at v0.1.0 lacks the observability types this module uses, so it did not build outside this repository. No code changes.

In this repository the module was first tagged `filelock/v0.1.0` (2026-05-04). The v0.1.0 – v0.2.1 entries below are its history from before it moved here and do not match the tags of this repository.


## [v0.2.1] - 2026-05-04

### Changed

- **Moved `gocronlock` to a separate Go module** at
  `github.com/ubgo/lock/contrib/gocronlock`. The core
  `github.com/ubgo/lock/filelock` `go.mod` no longer requires
  `github.com/go-co-op/gocron/v2`, `github.com/google/uuid`,
  `github.com/jonboulle/clockwork`, or `github.com/robfig/cron/v3`.
  Users that need the gocron adapter add it explicitly with
  `go get github.com/ubgo/lock/contrib/gocronlock`.

### Migration

The import path moved:

```diff
- import "github.com/ubgo/lock/filelock/gocronlock"
+ import "github.com/ubgo/lock/contrib/gocronlock"
```

The package API (`gocronlock.New`) is unchanged.

## [v0.2.0] - 2026-05-02

### Added

- **`Factory` pattern.** `filelock.NewFactory(opts...)` carries shared
  config (typically `WithDir`) so the 28-cron-singletons-share-one-tempdir
  case collapses to one line per call site.
- **`Holder` type.** `Acquire(ctx)` now returns a `*Holder` instead of
  the calling `*Lock` mutating in place. Idempotent `Release` makes
  `defer holder.Release()` safe alongside explicit cleanup.
- **`WithLock(ctx, name, fn, opts...)` helper** on both `Factory` and
  the top-level package — collapses `Acquire → defer Release → fn()`
  into one call. Releases on panic.
- **Context support.** Every Acquire takes `context.Context`; cancelled
  contexts return `ctx.Err()` without touching the filesystem.
- **Marker file format** with identity (`pid`, `pid_start`, `host`,
  `acquired`) and debug (`strategy`, `stale_after`, `max_concurrent`,
  `slot`, `trace_id`) fields. Operators reading `cat <marker>.lock`
  see who held the lock and what they thought their config was.
  Identity fields are read by `Acquire`; debug fields are display-only.
- **PID liveness probe.** Linux + Darwin via `kill(2)` signal 0;
  Windows via `OpenProcess`. Linux additionally compares process start
  time (`/proc/<pid>/stat`) to detect PID reuse.
- **`StaleStrategy` enum** (`PIDFirst` / `PIDOnly` / `TimeOnly`)
  controlling how Acquire decides whether an existing marker is held
  or stale. `PIDFirst` is the default; falls back to the time window
  on inconclusive probes (cross-host, cross-UID).
- **`WithStaleAfter(d)`** time-based stale-takeover window. Per-call
  override of the factory default.
- **Semaphore mode.** `WithMaxConcurrent(n)` allows up to N parallel
  holders for the same lock name. Layout:
  `<dir>/<name>.<slot>.lock` for `n>1`; singleton mode keeps the v0.1
  `<dir>/<name>.lock` path for backwards compatibility of the
  on-disk artifact.
- **`Factory.Sweep(ctx)`** periodic cleanup of crashed-process
  markers. Returns count reclaimed; race-tolerant via re-read before
  remove.
- **Fencing tokens** via `Holder.Token()`. Per-name monotonic counter
  in `<dir>/<name>.fence` sidecar; usable downstream to reject
  writes from stale lock holders. Strict monotonicity in singleton
  mode; best-effort in semaphore mode (documented).
- **Observability hooks** via four interface-typed options:
  - `WithMetrics(MetricsRecorder)` — Prometheus / OTel meters / statsd.
  - `WithSpanStarter(SpanStarter)` — tracing.
  - `WithLogger(*slog.Logger)` — stdlib structured logging.
  - `WithTraceIDExtractor(...)` — writes the active OTel TraceID into
    the marker's `trace_id` debug field so operators can jump from a
    stale marker to the originating trace.
- **`Factory.AsLocker()` / `Lock.AsLocker()`** adapters returning
  the shared `github.com/ubgo/lock.Locker` interface for
  backend-agnostic call sites.
- **`memlock` subpackage** — in-memory factory with the same shape,
  drop-in for unit tests. No filesystem, no PID, no marker —
  millisecond-fast and zero flakiness.
- **`gocronlock` subpackage** — adapter to
  `github.com/go-co-op/gocron/v2.Locker`. Drop into
  `gocron.WithDistributedLocker(...)` for instant cron-singleton
  mode without per-job boilerplate.

### Changed

- **`Acquire(ctx)` returns `*Holder`** instead of mutating the
  receiver. Callers update `holder, err := l.Acquire(ctx)` →
  `defer holder.Release()`.
- **`Release` moved from `*Lock` to `*Holder`.** A Lock is config; a
  Holder is the live acquired state.
- **Default `StaleStrategy` is `PIDFirst`** with no time window. v0.1
  callers see no behaviour change unless they configure stale takeover.

### Removed

- **`Lock.IsLocked()`** — load-bearing on the broken
  `IsLocked → Acquire` TOCTOU pattern. Migration: just call
  `Acquire`; check `errors.Is(err, ErrLocked)`. See MISSION §2.1.

### Fixed

- Crashed-process markers are now reclaimable. v0.1 left them
  forever; v0.2's PID probe + stale window + Sweep cover every
  realistic recovery path.

## [v0.1.0] - 2026-05-01

### Added

- Initial release.
- Marker-file advisory lock with atomic `O_CREATE|O_EXCL` acquisition.
- Default directory is `os.TempDir()`; override with `WithDir`.
- `Acquire`, `Release`, `IsLocked`, `Path`.
- Stdlib-only — zero third-party dependencies.

[Unreleased]: https://github.com/ubgo/lock/filelock/compare/v0.2.1...HEAD
[v0.2.1]: https://github.com/ubgo/lock/filelock/releases/tag/v0.2.1
[v0.2.0]: https://github.com/ubgo/lock/filelock/releases/tag/v0.2.0
[v0.1.0]: https://github.com/ubgo/lock/filelock/releases/tag/v0.1.0
