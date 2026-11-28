package filelock

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// A holder whose marker was taken over as stale (a wrongly sized
// window) must not delete the new holder's marker when it releases.
// Before the fix Release removed whatever file was at the path, so a
// third caller could acquire while the second still ran.
func TestReleaseDoesNotDeleteTakenOverMarker(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	restore := setNow(now)
	defer func() { restore() }()

	opts := []Option{WithDir(dir), WithStaleStrategy(StaleStrategyTimeOnly), WithStaleAfter(time.Hour)}
	a, err := New("job", opts...).Acquire(context.Background())
	if err != nil {
		t.Fatalf("A acquire: %v", err)
	}

	// A is still running but its window has passed: B takes over.
	setNow(now.Add(2 * time.Hour))
	b, err := New("job", opts...).Acquire(context.Background())
	if err != nil {
		t.Fatalf("B takeover: %v", err)
	}
	defer func() { _ = b.Release() }()

	if err := a.Release(); !errors.Is(err, ErrLockLost) {
		t.Fatalf("A release after takeover = %v, want ErrLockLost", err)
	}
	m, err := readMarker(b.Path())
	if err != nil {
		t.Fatalf("B's marker after A's release: %v", err)
	}
	if m.owner != b.owner {
		t.Fatalf("marker owner = %q, want B's %q", m.owner, b.owner)
	}
	if _, err := New("job", opts...).Acquire(context.Background()); !errors.Is(err, ErrLocked) {
		t.Fatalf("third acquire while B holds = %v, want ErrLocked", err)
	}
	if err := b.Release(); err != nil {
		t.Fatalf("B release: %v", err)
	}
	if _, err := os.Stat(b.Path()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("marker after B release: %v", err)
	}
}

// Many callers that find the same stale marker at the same moment:
// exactly one may take it over. Before the fix each renamed its own
// marker into place and several "won".
func TestStaleTakeoverHasExactlyOneWinner(t *testing.T) {
	for round := 0; round < 20; round++ {
		dir := t.TempDir()
		now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
		restore := setNow(now)
		writeMarkerForTest(t, dir, "job", marker{
			pid:      999999,
			host:     "some-other-host",
			acquired: now.Add(-2 * time.Hour),
		})

		const n = 32
		var (
			wg      sync.WaitGroup
			start   = make(chan struct{})
			won     atomic.Int32
			holders = make([]*Holder, n)
			errs    = make([]error, n)
		)
		for i := 0; i < n; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				<-start
				holders[i], errs[i] = New("job", WithDir(dir), WithStaleAfter(time.Hour)).Acquire(context.Background())
				if errs[i] == nil {
					won.Add(1)
				}
			}(i)
		}
		close(start)
		wg.Wait()
		restore()
		for i, err := range errs {
			if err != nil && !errors.Is(err, ErrLocked) {
				t.Fatalf("round %d caller %d: %v", round, i, err)
			}
		}
		if got := won.Load(); got != 1 {
			t.Fatalf("round %d: %d callers took over the stale marker, want exactly 1", round, got)
		}
		for _, h := range holders {
			if h != nil {
				if err := h.Release(); err != nil {
					t.Fatalf("release: %v", err)
				}
			}
		}
	}
}

// The same as above with separate processes: the test binary is
// started N times, each tries to take over one stale marker and
// reports WON or LOCKED.
func TestStaleTakeoverHasExactlyOneWinnerAcrossProcesses(t *testing.T) {
	if os.Getenv("FILELOCK_TEST_HELPER") == "takeover" {
		helperTakeover()
		return
	}
	if runtime.GOOS == "windows" {
		t.Skip("helper-process test wired for unix only")
	}
	if testing.Short() {
		t.Skip("spawns processes")
	}
	for round := 0; round < 3; round++ {
		dir := t.TempDir()
		writeMarkerForTest(t, dir, "job", marker{
			pid:      999999,
			host:     "some-other-host",
			acquired: time.Now().Add(-2 * time.Hour),
		})
		startFile := filepath.Join(dir, "go")

		const n = 6
		cmds := make([]*exec.Cmd, n)
		outs := make([]*bufio.Reader, n)
		stdins := make([]interface{ Close() error }, n)
		for i := range cmds {
			cmd := exec.Command(os.Args[0], "-test.run=^TestStaleTakeoverHasExactlyOneWinnerAcrossProcesses$")
			cmd.Env = append(os.Environ(), "FILELOCK_TEST_HELPER=takeover", "FILELOCK_TEST_DIR="+dir, "FILELOCK_TEST_START="+startFile)
			stdin, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			stdout, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatalf("start helper: %v", err)
			}
			cmds[i], outs[i], stdins[i] = cmd, bufio.NewReader(stdout), stdin
		}
		// Every helper waits for the start file, so they race together.
		for i := range cmds {
			if line, err := outs[i].ReadString('\n'); err != nil || strings.TrimSpace(line) != "READY" {
				t.Fatalf("helper %d: %q %v", i, line, err)
			}
		}
		if err := os.WriteFile(startFile, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		won := 0
		for i := range cmds {
			line, err := outs[i].ReadString('\n')
			if err != nil {
				t.Fatalf("helper %d result: %v", i, err)
			}
			switch strings.TrimSpace(line) {
			case "WON":
				won++
			case "LOCKED":
			default:
				t.Fatalf("helper %d: %q", i, line)
			}
		}
		for i := range cmds {
			_ = stdins[i].Close()
			if err := cmds[i].Wait(); err != nil {
				t.Fatalf("helper %d exit: %v", i, err)
			}
		}
		if won != 1 {
			t.Fatalf("round %d: %d processes took over the stale marker, want exactly 1", round, won)
		}
		if _, err := os.Stat(filepath.Join(dir, "job.lock")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("marker after the winner released: %v", err)
		}
	}
}

// helperTakeover is the child side of the cross-process test.
func helperTakeover() {
	dir := os.Getenv("FILELOCK_TEST_DIR")
	startFile := os.Getenv("FILELOCK_TEST_START")
	fmt.Println("READY")
	for {
		if _, err := os.Stat(startFile); err == nil {
			break
		}
		time.Sleep(200 * time.Microsecond)
	}
	h, err := New("job", WithDir(dir), WithStaleAfter(time.Hour)).Acquire(context.Background())
	switch {
	case err == nil:
		fmt.Println("WON")
	case errors.Is(err, ErrLocked):
		fmt.Println("LOCKED")
	default:
		fmt.Println("ERR " + err.Error())
	}
	buf := make([]byte, 1)
	_, _ = os.Stdin.Read(buf)
	if h != nil {
		if err := h.Release(); err != nil {
			os.Exit(3)
		}
	}
	os.Exit(0)
}

// In semaphore mode every slot holder bumps one per-name counter.
// Before the fix two near-simultaneous bumps could read the same value
// and hand out the same token.
func TestSemaphoreTokensAreUnique(t *testing.T) {
	dir := t.TempDir()
	const n = 16
	for round := 0; round < 20; round++ {
		var (
			wg     sync.WaitGroup
			start  = make(chan struct{})
			tokens = make([]uint64, n)
			hs     = make([]*Holder, n)
		)
		for i := 0; i < n; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				<-start
				h, err := New("sem", WithDir(dir), WithMaxConcurrent(n)).Acquire(context.Background())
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
	// The counter holds the number of acquires: every bump counted.
	data, err := os.ReadFile(fencePath(dir, "sem"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := strconv.ParseUint(strings.TrimSpace(string(data)), 10, 64)
	if err != nil || got != 20*n {
		t.Fatalf("fence = %q (%v), want %d", data, err, 20*n)
	}
}
