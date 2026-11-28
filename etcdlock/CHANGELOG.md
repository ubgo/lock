# Changelog

All notable changes to this project will be documented in this file.

## [Unreleased]

## [v0.1.3] - 2026-11-28

### Fixed

- A release no longer depends on a context that may have ended. `Release()` runs on its own background context bounded by 5s; `ReleaseContext(ctx)` runs the unlock and the lease revoke on a context detached from ctx and bounded by 5s, returns the real result when ctx was already done, and stops waiting (the release finishes in the background) if ctx ends mid-release. The `AsLocker` adapter's `Release()` no longer uses the context passed to `Acquire`. Before, the unlock failed and Release returned an error (the session close still revoked the lease). The lease is now revoked with the bounded context instead of `Session.Close`'s TTL-long one.

### Added

- `Holder.Lost()` / `Holder.Err()` and `ErrLockLost`: closed when the session ends while the lock is held (lease expired after a keepalive failure longer than the TTL, revoked, client closed). Before, the Holder had no signal. `Release` then returns an error wrapping `ErrLockLost`. Satisfies `github.com/ubgo/lock.LossNotifier`; the `AsLocker` adapter forwards `Lost`, `Err` and `ReleaseContext`.
- `Holder.LeaseID()`.
- A live test that the lock outlives the Acquire context past the lease TTL (the v0.1.2 keepalive fix), run against etcd 3.5.16.

## [v0.1.2] - 2026-11-28

### Fixed

- The lease keepalive no longer stops when the context passed to `Acquire` ends. The session was built on that context, so a Holder acquired with a short request or timeout context lost its lock one TTL later while still believing it held it. The lease is now granted with the Acquire context and kept alive until `Release`.

### Changed

- Docs: semaphore mode and the observability options are documented; the token is described as the revision at which the lock was won; the "FIFO fairness" claim is removed (`TryLock` does not queue); `WithTTL` raises values below 5s to 5s.

## [v0.1.1] - 2026-11-28

### Changed

- Requires `github.com/ubgo/lock` v0.1.1: the module proxy's copy of the root module at v0.1.0 lacks the observability types this module uses, so it did not build outside this repository. No code changes.

## [v0.1.0] - 2026-05-04

### Added

- Initial release.
- etcd-backed distributed advisory lock built on
  `go.etcd.io/etcd/client/v3/concurrency.Mutex`. Each Acquire creates
  a new etcd Session (lease + auto-keepalive); `TryLock` is used so
  Acquire is non-blocking — matches the family contract.
- Lease-based crash safety: if the holder dies, the lease expires
  after the configured TTL and etcd deletes the key automatically.
- Globally-monotonic fencing tokens via etcd's `mod_revision` — a
  stronger guarantee than per-name counters, since mod_revision is
  ordered across the whole cluster.
- Same Factory + Holder + AsLocker shape as the rest of the
  ubgo/lock-* family.
- Tests gate on `ETCDLOCK_TEST_ENDPOINTS`; CI runs against an
  etcd:v3.5 service container.

[Unreleased]: https://github.com/ubgo/lock/compare/etcdlock/v0.1.1...HEAD
[v0.1.1]: https://github.com/ubgo/lock/releases/tag/etcdlock/v0.1.1
[v0.1.0]: https://github.com/ubgo/lock/etcdlock/releases/tag/v0.1.0
