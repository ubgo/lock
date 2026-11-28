package flock_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/ubgo/lock/flock"
)

// In semaphore mode every slot holder bumps one per-name counter.
// Before the fix two near-simultaneous bumps could read the same value
// and hand out the same token.
func TestSemaphoreTokensAreUniqueFlock(t *testing.T) {
	dir := t.TempDir()
	const n = 16
	const rounds = 20
	for round := 0; round < rounds; round++ {
		var (
			wg     sync.WaitGroup
			start  = make(chan struct{})
			tokens = make([]uint64, n)
			hs     = make([]*flock.Holder, n)
		)
		for i := 0; i < n; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				<-start
				h, err := flock.New("sem", flock.WithDir(dir), flock.WithMaxConcurrent(n)).Acquire(context.Background())
				if err != nil {
					t.Errorf("acquire: %v", err)
					return
				}
				hs[i], tokens[i] = h, h.Token()
			}(i)
		}
		close(start)
		wg.Wait()
		seen := map[uint64]bool{}
		for _, tok := range tokens {
			if tok == 0 {
				t.Fatalf("round %d: zero token", round)
			}
			if seen[tok] {
				t.Fatalf("round %d: token %d handed out twice: %v", round, tok, tokens)
			}
			seen[tok] = true
		}
		for _, h := range hs {
			if h != nil {
				_ = h.Release()
			}
		}
	}
	data, err := os.ReadFile(filepath.Join(dir, "sem.fence"))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := strconv.ParseUint(strings.TrimSpace(string(data)), 10, 64); err != nil || got != rounds*n {
		t.Fatalf("fence = %q (%v), want %d", data, err, rounds*n)
	}
}

// A corrupt sidecar used to read as 0 and restart tokens at 1. Now
// Acquire fails and does not hold the lock.
func TestCorruptFenceFailsAcquireFlock(t *testing.T) {
	dir := t.TempDir()
	fence := filepath.Join(dir, "corrupt.fence")
	if err := os.WriteFile(fence, []byte("garbage\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	l := flock.New("corrupt", flock.WithDir(dir))
	if h, err := l.Acquire(context.Background()); err == nil {
		_ = h.Release()
		t.Fatalf("Acquire with corrupt fence succeeded with token %d", h.Token())
	} else if errors.Is(err, flock.ErrLocked) {
		t.Fatalf("Acquire = %v, want a fence error", err)
	}
	// The failed Acquire must not keep the kernel lock.
	if err := os.WriteFile(fence, []byte("7\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	h, err := l.Acquire(context.Background())
	if err != nil {
		t.Fatalf("Acquire after fixing fence: %v", err)
	}
	defer func() { _ = h.Release() }()
	if h.Token() != 8 {
		t.Fatalf("token = %d, want 8", h.Token())
	}
}
