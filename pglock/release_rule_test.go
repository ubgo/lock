package pglock_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ubgo/lock/pglock"
)

// Before the fix the AsLocker adapter released with the context passed
// to Acquire; once that ended pg_advisory_unlock failed, the
// connection was closed to drop the lock, and Release returned an
// error although the lock was gone.
func TestAdapterReleaseAfterAcquireContextEnded(t *testing.T) {
	p := pool(t)
	f := pglock.NewFactory(p)
	ctx, cancel := context.WithCancel(context.Background())
	h, err := f.AsLocker().Acquire(ctx, "rr-adapter")
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := h.Release(); err != nil {
		t.Fatalf("Release after the Acquire context ended: %v", err)
	}
	h2, err := f.Acquire(context.Background(), "rr-adapter")
	if err != nil {
		t.Fatalf("Acquire after Release = %v", err)
	}
	_ = h2.Release()
}

func TestReleaseContextWithEndedContextUnlocks(t *testing.T) {
	p := pool(t)
	f := pglock.NewFactory(p)
	h, err := f.Acquire(context.Background(), "rr-ended")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := h.ReleaseContext(ctx); err != nil {
		t.Fatalf("ReleaseContext(ended ctx) = %v", err)
	}
	h2, err := f.Acquire(context.Background(), "rr-ended")
	if err != nil {
		t.Fatalf("Acquire after release = %v", err)
	}
	_ = h2.Release()
}

func TestWithLockReleasesAfterDeadline(t *testing.T) {
	p := pool(t)
	f := pglock.NewFactory(p)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	err := f.WithLock(ctx, "rr-deadline", func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("WithLock = %v, want only the job's DeadlineExceeded", err)
	}
	h, err := f.Acquire(context.Background(), "rr-deadline")
	if err != nil {
		t.Fatalf("Acquire after WithLock = %v", err)
	}
	_ = h.Release()
}
