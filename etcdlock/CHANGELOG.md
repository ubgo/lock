# Changelog

All notable changes to this project will be documented in this file.

## [Unreleased]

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
