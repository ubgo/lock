package etcdlock_test

import (
	"context"
	"errors"
	"testing"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"

	"github.com/ubgo/lock"
	"github.com/ubgo/lock/etcdlock"
)

func keyExists(t *testing.T, cli *clientv3.Client, key string) bool {
	t.Helper()
	resp, err := cli.Get(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	return resp.Count > 0
}

// Before the fix the AsLocker adapter released with the context passed
// to Acquire; once that ended the unlock failed and Release returned
// an error (the session close still revoked the lease).
func TestAdapterReleaseAfterAcquireContextEnded(t *testing.T) {
	cli := client(t)
	f := etcdlock.NewFactory(cli, etcdlock.WithKeyPrefix("/test/rr-adapter"))
	ctx, cancel := context.WithCancel(context.Background())
	h, err := f.AsLocker().Acquire(ctx, "job")
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := h.Release(); err != nil {
		t.Fatalf("Release after the Acquire context ended: %v", err)
	}
	h2, err := f.Acquire(context.Background(), "job")
	if err != nil {
		t.Fatalf("Acquire after Release = %v", err)
	}
	_ = h2.Release()
}

func TestReleaseContextWithEndedContextFreesLock(t *testing.T) {
	cli := client(t)
	f := etcdlock.NewFactory(cli, etcdlock.WithKeyPrefix("/test/rr-ended"))
	h, err := f.Acquire(context.Background(), "job")
	if err != nil {
		t.Fatal(err)
	}
	key := h.Key()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := h.ReleaseContext(ctx); err != nil {
		t.Fatalf("ReleaseContext(ended ctx) = %v", err)
	}
	if keyExists(t, cli, key) {
		t.Fatal("lock key still present after ReleaseContext")
	}
}

// The keepalive must outlive the Acquire context (fixed in v0.1.2,
// first run against a real etcd here): a Holder acquired with a short
// context keeps its lock past the lease TTL.
func TestLockOutlivesAcquireContextPastTTL(t *testing.T) {
	if testing.Short() {
		t.Skip("waits past a 5s lease TTL")
	}
	cli := client(t)
	f := etcdlock.NewFactory(cli, etcdlock.WithKeyPrefix("/test/keepalive"), etcdlock.WithTTL(5*time.Second))
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	h, err := f.Acquire(ctx, "job")
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Release() }()
	time.Sleep(8 * time.Second) // past the 5s TTL
	if !keyExists(t, cli, h.Key()) {
		t.Fatal("lock key gone after the Acquire context ended: keepalive stopped")
	}
	if _, err := f.Acquire(context.Background(), "job"); !errors.Is(err, etcdlock.ErrLocked) {
		t.Fatalf("second Acquire = %v, want ErrLocked", err)
	}
	select {
	case <-h.Lost():
		t.Fatalf("Lost closed while the keepalive runs: %v", h.Err())
	default:
	}
}

// Before the fix the Holder had no signal when its lease ended.
func TestLostClosesWhenLeaseRevoked(t *testing.T) {
	cli := client(t)
	// The client learns of a revoked lease at its next keepalive
	// (every TTL/3), so use the shortest TTL.
	f := etcdlock.NewFactory(cli, etcdlock.WithKeyPrefix("/test/lost"), etcdlock.WithTTL(5*time.Second))
	h, err := f.Acquire(context.Background(), "job")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-h.Lost():
		t.Fatal("Lost closed while held")
	case <-time.After(100 * time.Millisecond):
	}
	// An operator (or etcd, after a partition longer than the TTL)
	// ends the lease.
	if _, err := cli.Revoke(context.Background(), h.LeaseID()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-h.Lost():
	case <-time.After(10 * time.Second):
		t.Fatal("Lost not closed after the lease was revoked")
	}
	if !errors.Is(h.Err(), etcdlock.ErrLockLost) {
		t.Fatalf("Err = %v, want ErrLockLost", h.Err())
	}
	if err := h.Release(); !errors.Is(err, etcdlock.ErrLockLost) {
		t.Fatalf("Release after loss = %v, want ErrLockLost", err)
	}
}

type lossNotifier interface {
	Lost() <-chan struct{}
	Err() error
}

func TestLostThroughAdapterAndNotOnRelease(t *testing.T) {
	cli := client(t)
	f := etcdlock.NewFactory(cli, etcdlock.WithKeyPrefix("/test/lost-adapter"))
	h, err := f.AsLocker().Acquire(context.Background(), "job")
	if err != nil {
		t.Fatal(err)
	}
	ln, ok := h.(lossNotifier)
	if !ok {
		t.Fatal("adapter holder does not implement LossNotifier")
	}
	if err := h.Release(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ln.Lost():
		t.Fatal("Lost closed by Release")
	case <-time.After(200 * time.Millisecond):
	}
	var _ lock.Holder = h
}
