package pglock_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ubgo/lock"
	"github.com/ubgo/lock/pglock"
)

// terminateHolder ends the server session that holds key, as an
// operator's pg_terminate_backend or a server restart would.
func terminateHolder(t *testing.T, f *pglock.Factory, key int64) {
	t.Helper()
	p := pool(t)
	var n int
	err := p.QueryRow(context.Background(), `
		SELECT count(pg_terminate_backend(pid)) FROM pg_locks
		WHERE locktype = 'advisory' AND objsubid = 1 AND granted
		  AND ((classid::bigint << 32) | objid::bigint) = $1`, key).Scan(&n)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("terminated %d sessions, want 1", n)
	}
}

// Before the fix a pglock Holder had no way to learn that its session
// had ended: it kept running until Release returned an error.
func TestLostClosesWhenSessionEnds(t *testing.T) {
	p := pool(t)
	f := pglock.NewFactory(p, pglock.WithHealthCheck(50*time.Millisecond))
	h, err := f.Acquire(context.Background(), "lost-session")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-h.Lost():
		t.Fatal("Lost closed while the session is alive")
	case <-time.After(200 * time.Millisecond):
	}
	if h.Err() != nil {
		t.Fatalf("Err while held = %v", h.Err())
	}

	terminateHolder(t, f, h.Key())
	select {
	case <-h.Lost():
	case <-time.After(5 * time.Second):
		t.Fatal("Lost not closed after the session was terminated")
	}
	if !errors.Is(h.Err(), pglock.ErrLockLost) {
		t.Fatalf("Err = %v, want ErrLockLost", h.Err())
	}
	// The lock is free for others, and Release reports the loss.
	h2, err := f.Acquire(context.Background(), "lost-session")
	if err != nil {
		t.Fatalf("Acquire after the session ended = %v", err)
	}
	defer func() { _ = h2.Release() }()
	if err := h.Release(); !errors.Is(err, pglock.ErrLockLost) {
		t.Fatalf("Release after loss = %v, want ErrLockLost", err)
	}
}

// lossNotifier is github.com/ubgo/lock.LossNotifier, spelled out so
// this module's tests also build against root tags that predate it.
type lossNotifier interface {
	Lost() <-chan struct{}
	Err() error
}

// Through AsLocker the same signal is visible (lock.Lost / lock.LostErr
// use this interface).
func TestLostThroughAdapter(t *testing.T) {
	p := pool(t)
	f := pglock.NewFactory(p, pglock.WithHealthCheck(50*time.Millisecond))
	h, err := f.AsLocker().Acquire(context.Background(), "lost-adapter")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Release() }()
	ln, ok := h.(lossNotifier)
	if !ok {
		t.Fatal("adapter holder does not implement LossNotifier")
	}
	terminateHolder(t, f, pglock.New(p, "lost-adapter").Key())
	select {
	case <-ln.Lost():
	case <-time.After(5 * time.Second):
		t.Fatal("Lost not closed through the adapter")
	}
	if !errors.Is(ln.Err(), pglock.ErrLockLost) {
		t.Fatalf("Err = %v", ln.Err())
	}
	var _ lock.Holder = h
}

// With the health check off nothing pings; a healthy Holder releases
// normally and Lost stays open.
func TestHealthCheckOff(t *testing.T) {
	p := pool(t)
	f := pglock.NewFactory(p, pglock.WithHealthCheck(0))
	h, err := f.Acquire(context.Background(), "lost-off")
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Release(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-h.Lost():
		t.Fatal("Lost closed by a normal Release")
	default:
	}
}
