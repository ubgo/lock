package pgleaselock_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ubgo/lock"
	"github.com/ubgo/lock/pgleaselock"
)

// Before the fix the AsLocker adapter released with the context passed
// to Acquire; once that ended the release failed and the lease stayed
// held until its TTL.
func TestAdapterReleaseAfterAcquireContextEnded(t *testing.T) {
	db, opt := setup(t)
	f := pgleaselock.NewFactory(db, opt, pgleaselock.WithTTL(time.Minute))
	ctx, cancel := context.WithCancel(context.Background())
	h, err := f.AsLocker().Acquire(ctx, "job")
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := h.Release(); err != nil {
		t.Fatalf("Release after the Acquire context ended: %v", err)
	}
	l, err := f.Inspect(context.Background(), "job")
	if err != nil {
		t.Fatal(err)
	}
	if l.Held {
		t.Fatal("lease still held after Release")
	}
}

func TestReleaseContextWithEndedContextFreesLease(t *testing.T) {
	db, opt := setup(t)
	f := pgleaselock.NewFactory(db, opt, pgleaselock.WithTTL(time.Minute))
	h, err := f.Acquire(context.Background(), "job")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := h.ReleaseContext(ctx); err != nil {
		t.Fatalf("ReleaseContext(ended ctx) = %v", err)
	}
	h2, err := f.Acquire(context.Background(), "job")
	if err != nil {
		t.Fatalf("Acquire after ReleaseContext(ended ctx) = %v (lease left held)", err)
	}
	_ = h2.Release()
}

func TestWithLockReleasesAfterDeadline(t *testing.T) {
	db, opt := setup(t)
	f := pgleaselock.NewFactory(db, opt, pgleaselock.WithTTL(time.Minute))
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	err := f.WithLock(ctx, "job", func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("WithLock = %v, want the job's DeadlineExceeded", err)
	}
	h, err := f.Acquire(context.Background(), "job")
	if err != nil {
		t.Fatalf("Acquire after WithLock hit its deadline = %v (lease left held)", err)
	}
	_ = h.Release()
}

func TestGroupReleaseContextWithEndedContext(t *testing.T) {
	db, opt := setup(t)
	f := pgleaselock.NewFactory(db, opt, pgleaselock.WithTTL(time.Minute))
	g, err := f.AcquireAll(context.Background(), []string{"a", "b"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := g.ReleaseContext(ctx); err != nil {
		t.Fatalf("Group.ReleaseContext(ended ctx) = %v", err)
	}
	g2, err := f.AcquireAll(context.Background(), []string{"a", "b"})
	if err != nil {
		t.Fatalf("AcquireAll after release = %v", err)
	}
	_ = g2.Release()
}

// The adapter forwards Lost/Err and ReleaseContext, so the root
// helpers work through AsLocker.
func TestAdapterForwardsLossAndContextRelease(t *testing.T) {
	db, opt := setup(t)
	f := pgleaselock.NewFactory(db, opt, pgleaselock.WithTTL(time.Minute))
	h, err := f.AsLocker().Acquire(context.Background(), "job")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := h.(interface {
		Lost() <-chan struct{}
		Err() error
	}); !ok {
		t.Fatal("adapter holder does not expose Lost/Err")
	}
	cr, ok := h.(interface {
		ReleaseContext(context.Context) error
	})
	if !ok {
		t.Fatal("adapter holder does not expose ReleaseContext")
	}
	if err := cr.ReleaseContext(context.Background()); err != nil {
		t.Fatal(err)
	}
	var _ lock.Holder = h
}
