# Contributing to ubgo/lock

Thanks for your interest in `ubgo/lock`. This repository is licensed under the **Apache License 2.0**. Pull requests are welcome.

## Scope

The root package `github.com/ubgo/lock` is **deliberately tiny**. The interface is:

```go
type Locker interface {
    Acquire(ctx context.Context, name string) (Holder, error)
}
type Holder interface {
    Release() error
}
var ErrLocked = errors.New("lock: locked")
```

The root package also defines the observability types every backend aliases (`MetricsRecorder`, `SpanStarter`, `TraceIDExtractor` and the `Outcome*` constants, in `observe.go`).

PRs that add methods, options, or types to the public surface need a strong rationale — typically: a real consumer needs polymorphism over a feature that more than one of `filelock`/`flock`/`etcdlock`/`pglock`/`pgleaselock`/`redislock` supports.

PRs in scope:

- Documentation improvements (godoc, examples, README)
- Tests of the interface contract
- Bug fixes (rare for an interface-only package)

PRs out of scope:

- Adding fencing tokens, auto-renewal, max-concurrent, sweep, etc. to the interface — these belong on the concrete backend's typed surface
- New `Locker` implementations in the root package — each backend is its own Go module in a subdirectory (`filelock/`, `redislock/`, …) with its own `go.mod`, tags (`<dir>/vX.Y.Z`), README and CHANGELOG
- Retry / backoff helpers — caller's responsibility

## Workflow

1. Open an issue first for anything beyond a tiny fix.
2. Fork + branch named after the issue.
3. Run local checks: `task ci`.
4. Use Conventional Commits for the PR title.

## Code conventions

- **Stdlib-only root.** The root `go.mod` must have zero third-party `require` lines. Backends may require only what their mechanism needs.
- **Race detector mandatory.** Every test must pass under `-race`.
- **One file per table.** A backend that owns a database table declares it in its own `table_<name>.go` (`pgleaselock/table_lease.go`): a comment saying what one row is, then one column per line with its type, nullability and default on that line, then the key, indexes and constraints, each with a comment naming the query or rule it serves. A change to a declared table raises the module's `Generation` and rewrites `testdata/generations.txt`.
- **Public API stability.** Once the module reaches v1.0.0, breaking changes require a major version bump and a strong rationale.

## License of contributions

By submitting a pull request, you agree that your contribution is provided under the same Apache License 2.0 as the rest of the repository.
