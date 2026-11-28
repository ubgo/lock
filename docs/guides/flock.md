# flock — guide

> Kernel-fenced advisory lock for cooperating processes on the same
> machine. The kernel releases the lock the instant your process
> exits — no PID probe, no stale window, no Sweep, no operator pages
> at 3am.

## When to use flock

**Pick flock when:**

- You're locking on a single host.
- Crash safety matters and you want it kernel-guaranteed without
  any markers, TTLs, or Sweeps to manage.
- You want a small API surface — fewer options to learn and configure.
- You don't need operator-readable markers.

**Don't pick flock when:**

- Multiple hosts need coordination — flock on NFS is unreliable.
- You want to inspect a `.lock` file and see who holds it (use
  `filelock` instead — its markers carry full identity info).
- You need a fencing token another host or transaction can check — flock's token lives in a local sidecar file; use `pgleaselock` or `etcdlock`.

## Quickstart

```go
import (
    "context"
    "errors"
    "log"

    "github.com/ubgo/lock/flock"
)

func nightlyImport(ctx context.Context) error {
    fl := flock.New("nightly-import", flock.WithDir("/var/run/myservice"))

    holder, err := fl.Acquire(ctx)
    if errors.Is(err, flock.ErrLocked) {
        log.Println("another run is in progress; skipping")
        return nil
    }
    if err != nil { return err }
    defer holder.Release()

    return runImport(ctx)
}
```

## How it works

`flock` is a thin wrapper over the OS's native advisory locking
primitive:

- **Linux / macOS / BSD** — `flock(fd, LOCK_EX|LOCK_NB)`.
- **Windows** — `LockFileEx(handle, LOCKFILE_EXCLUSIVE_LOCK | LOCKFILE_FAIL_IMMEDIATELY)`.

The kernel records the lock against the file descriptor / handle.
**The instant the descriptor closes** (clean Release, process
exit, OOM kill, panic, kernel panic, power loss), the kernel
releases the lock. The next Acquire from any process sees a free
lock immediately.

This is the killer feature — no marker file body to parse, no PID
probe, no TTL, no Sweep, no operator pages when a cron crashes
mid-run.

### Implementation detail: the lock belongs to the open file

On Linux, macOS and the BSDs, `flock(2)` locks belong to the open file description, and on Windows `LockFileEx` locks belong to the handle. Every `Acquire` opens the file anew, so two `Acquire` calls for the same name in one process conflict exactly like two processes: the second returns `ErrLocked`. flock is not reentrant. (POSIX `fcntl` locks, which are per-process, are a different mechanism and are not used here.)

A child process started with an inherited descriptor shares the lock (Unix `fork`); Go's `os/exec` does not pass descriptors other than stdin/stdout/stderr unless you add them to `ExtraFiles`.

### Lock files stay after Release

`Release` closes the descriptor (the kernel drops the lock) and leaves the empty lock file in place. Deleting it would break mutual exclusion: a process that opened the file just before the delete would lock the old, now nameless file, while the next caller creates a new file at the same path and locks that one too. Expect one empty `<name>.lock` per name (and `<name>.<slot>.lock` per slot) plus a `<name>.fence` sidecar in the directory.

## API reference

```go
// Construction
fl := flock.New("name", flock.WithDir("/var/run"))
locks := flock.NewFactory(flock.WithDir("/var/run"))

// Acquire
holder, err := fl.Acquire(ctx)
holder, err := locks.Acquire(ctx, "name")
defer holder.Release()

// WithLock
err := locks.WithLock(ctx, "name", func(ctx context.Context) error {
    return doWork(ctx)
})

// Holder methods
holder.Release()       // Idempotent; closes the descriptor, keeps the file
holder.Path() string   // Lock file path
holder.Token() uint64  // Fencing token (per-name sidecar <dir>/<name>.fence)

// Backend-agnostic
var l lock.Locker = locks.AsLocker()
```

### Options

| Option | Default | Purpose |
|---|---|---|
| `WithDir(dir string)` | `os.TempDir()` | Where lock files live (created with `MkdirAll`). |
| `WithMaxConcurrent(n int)` | 1 | Semaphore mode: up to `n` holders, one lock file per slot (`<name>.<slot>.lock`). Every caller of a name must pass the same `n`. |
| `WithLogger`, `WithMetrics`, `WithSpanStarter`, `WithTraceIDExtractor` | off | Observability hooks. The trace ID only reaches log lines: there is no marker body to store it in. |

There is no TTL and no stale window: the kernel handles crash recovery.

### Fencing tokens

`Holder.Token()` comes from the per-name sidecar `<dir>/<name>.fence`, read, incremented and rewritten after the lock is taken while holding an exclusive advisory lock on `<dir>/<name>.fence.guard`. So every Acquire of a name gets a token strictly greater than all earlier ones and no two holders share one, in semaphore mode too. A token is never 0: if the sidecar cannot be read, parsed or written, Acquire drops the lock and returns the error (a corrupt sidecar is reported, not reset to 1). The counter is not fsynced, so after a host power loss it can be older than the last token handed out. The token is local to the host's filesystem; the `.fence.guard` file stays on disk like the lock files.

## Use cases

### 1. Cron-singleton — minimal API

```go
fl := flock.New("nightly-report", flock.WithDir("/var/run"))
holder, err := fl.Acquire(ctx)
if errors.Is(err, flock.ErrLocked) {
    return nil
}
defer holder.Release()
return generateReport(ctx)
```

Five lines including imports. No staleness window to tune.

### 2. Backend-agnostic — accept lock.Locker

```go
import "github.com/ubgo/lock"

type Service struct {
    locks lock.Locker
}

// Wire flock at startup:
//   svc := &Service{locks: flock.NewFactory(flock.WithDir(...)).AsLocker()}
//
// Wire memlock for tests:
//   svc := &Service{locks: memlock.NewFactory().AsLocker()}
```

### 3. Verify the kernel really releases (smoke test)

```sh
# Terminal 1:
$ go run ./cmd/lock-and-sleep    # acquires "/tmp/test.lock", sleeps
[pid 12345] holding the lock

# Terminal 2:
$ kill -9 12345
$ go run ./cmd/lock-and-sleep    # tries to acquire same name
[pid 12346] holding the lock     # succeeded — kernel released
```

With a marker-file lock you'd see ErrLocked until Sweep / takeover.
With flock the kernel cleans up automatically.

## Operational notes

### Inspecting a held lock

There's no marker body — just an empty file. To find who holds it:

```sh
$ lsof /var/run/job.lock      # Linux/macOS
COMMAND  PID    USER   FD   TYPE NAME
mybinary 12345  root   3uW  REG  /var/run/job.lock
```

The `W` in FD type means "exclusive lock held."

### Lock files are kept

`Holder.Release` only closes the descriptor; the empty lock file stays (see "Lock files stay after Release" above). Do not delete lock files of names that may still be in use. Removing them while no process runs is harmless.

### NFS — don't

`flock(2)` on Linux NFS works in newer kernels (4.0+), but not
universally. macOS NFS, Windows network shares, and older Linux
NFSv2/v3 may silently fall back to local-only locking — defeating
the cross-host coordination point. We don't recommend `flock` on
network filesystems. Use `redislock`, `pglock`, or `etcdlock`.

## Comparison vs filelock

| Concern | flock | filelock |
|---|---|---|
| Mechanism | `flock(2)` / `LockFileEx` (kernel) | Exclusively created marker file (userspace) |
| Crash recovery | Kernel — instant | PID probe + Sweep |
| Stale-marker risk | None | Visible until reclaimed |
| Operator visibility | empty file | Rich PID/host/strategy/etc. |
| Semaphore | ✅ `WithMaxConcurrent` | ✅ `WithMaxConcurrent` |
| Fencing tokens | ✅ per-name sidecar | ✅ per-name sidecar |
| API surface | Small | Rich (stale strategies, Sweep) |

**Pick flock for** zero-fuss single-host crash safety. **Pick filelock for** operator-readable markers and control over stale detection.

## Flaws

See [`docs/flaws.md` §flock](../flaws.md#flock) for the full
list. Highlights:

- **NFS support is platform-dependent** — don't trust it.
- **Lock files are kept** after Release (deleting them would break mutual exclusion).
- **Fencing tokens are local to the host** and not fsynced (a power loss can set the counter back).
- **No metadata** — use filelock if you need to see who holds a lock.

## Migration

From `gofrs/flock` — see [`docs/migration.md`](../migration.md).
