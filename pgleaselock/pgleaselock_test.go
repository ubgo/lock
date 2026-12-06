package pgleaselock_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib" // test-only driver; the module imports none
	"github.com/ubgo/lock"
	"github.com/ubgo/lock/pgleaselock"
	"github.com/ubgo/sqlb/contrib/migrate/migratetest"
)

// dsn returns the Postgres connection string for tests, or skips.
// Run locally with
// `PGLEASELOCK_TEST_DSN='postgres://user@localhost/db?sslmode=disable' go test`.
func dsn(t *testing.T) string {
	t.Helper()
	v := os.Getenv("PGLEASELOCK_TEST_DSN")
	if v == "" {
		t.Skip("PGLEASELOCK_TEST_DSN not set; skipping integration test")
	}
	return v
}

// openDB opens a *sql.DB through pgx's stdlib adapter on a schema of
// the test's own (migratetest.Postgres), set as every connection's
// search_path and dropped with its tables and migration ledger when the
// test ends.
func openDB(t *testing.T) *sql.DB {
	t.Helper()
	db := migratetest.Postgres(t, func(dsn string) (*sql.DB, error) { return sql.Open("pgx", dsn) }, dsn(t))
	db.SetMaxOpenConns(8)
	return db
}

// setup opens a DB and migrates a table private to this test. It
// returns the DB and the table option.
func setup(t *testing.T) (*sql.DB, pgleaselock.Option) {
	t.Helper()
	db := openDB(t)
	table := "lease_" + strings.ToLower(strings.NewReplacer("/", "_", "-", "_").Replace(t.Name()))
	if len(table) > 63 {
		table = table[:63]
	}
	opt := pgleaselock.WithTable(table)
	if err := pgleaselock.Migrate(context.Background(), db, opt); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return db, opt
}

// fakeClock is a movable clock for WithClock.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{t: time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

var ctx = context.Background()

// Contract shared by every backend (see the root lock_test.go) -------

func TestLockerContract(t *testing.T) {
	db, opt := setup(t)
	l := pgleaselock.NewFactory(db, opt).AsLocker()

	h, err := l.Acquire(ctx, "job")
	if err != nil {
		t.Fatalf("first Acquire: %v", err)
	}
	if _, err := l.Acquire(ctx, "job"); !errors.Is(err, lock.ErrLocked) {
		t.Fatalf("second Acquire: got %v, want lock.ErrLocked", err)
	}
	if _, err := l.Acquire(ctx, "other"); err != nil {
		t.Fatalf("different name must not conflict: %v", err)
	}
	if err := h.Release(); err != nil {
		t.Fatalf("Release: %v", err)
	}
	if err := h.Release(); err != nil {
		t.Fatalf("second Release must be a no-op, got %v", err)
	}
	h2, err := l.Acquire(ctx, "job")
	if err != nil {
		t.Fatalf("Acquire after Release: %v", err)
	}
	_ = h2.Release()

	single := pgleaselock.New(db, "single", opt).AsLocker()
	hs, err := single.Acquire(ctx, "ignored")
	if err != nil {
		t.Fatalf("Lock.AsLocker Acquire: %v", err)
	}
	_ = hs.Release()
}

func TestNotReentrant(t *testing.T) {
	db, opt := setup(t)
	f := pgleaselock.NewFactory(db, opt)
	h, err := f.Acquire(ctx, "x")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Release() }()
	if _, err := f.Acquire(ctx, "x"); !errors.Is(err, pgleaselock.ErrLocked) {
		t.Fatalf("same process, same name: got %v, want ErrLocked", err)
	}
}

// Many callers racing for a new key and for an expired key: exactly
// one wins each round.
func TestConcurrentAcquireOneWinner(t *testing.T) {
	db, opt := setup(t)
	clk := newFakeClock()
	f := pgleaselock.NewFactory(db, opt, pgleaselock.WithClock(clk.Now), pgleaselock.WithTTL(time.Minute))
	for round := uint64(1); round <= 3; round++ {
		var (
			wg     sync.WaitGroup
			mu     sync.Mutex
			fences []uint64
		)
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				h, err := f.Acquire(ctx, "race")
				if errors.Is(err, pgleaselock.ErrLocked) {
					return
				}
				if err != nil {
					t.Errorf("acquire: %v", err)
					return
				}
				mu.Lock()
				fences = append(fences, h.Token())
				mu.Unlock()
			}()
		}
		wg.Wait()
		if len(fences) != 1 || fences[0] != round {
			t.Fatalf("round %d: winners' fences %v, want exactly [%d]", round, fences, round)
		}
		clk.Advance(2 * time.Minute) // let it expire for the next round
	}
}

// Fence ---------------------------------------------------------------

func TestFenceRisesByOneAndReleaseKeepsIt(t *testing.T) {
	db, opt := setup(t)
	f := pgleaselock.NewFactory(db, opt)
	for want := uint64(1); want <= 5; want++ {
		h, err := f.Acquire(ctx, "fence")
		if err != nil {
			t.Fatal(err)
		}
		if h.Token() != want {
			t.Fatalf("fence: got %d, want %d", h.Token(), want)
		}
		if err := h.Release(); err != nil {
			t.Fatal(err)
		}
		l, err := f.Inspect(ctx, "fence")
		if err != nil {
			t.Fatal(err)
		}
		if !l.Exists || l.Fence != want || l.Held || !l.ExpiresAt.IsZero() {
			t.Fatalf("after release: %+v, want fence %d kept, not held, no expiry", l, want)
		}
	}
}

func TestFenceNeverGoesBackOnFailedTake(t *testing.T) {
	db, opt := setup(t)
	f := pgleaselock.NewFactory(db, opt)
	h, err := f.Acquire(ctx, "nb")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Release() }()
	for range 3 {
		if _, err := f.Acquire(ctx, "nb"); !errors.Is(err, pgleaselock.ErrLocked) {
			t.Fatalf("got %v, want ErrLocked", err)
		}
	}
	l, _ := f.Inspect(ctx, "nb")
	if l.Fence != h.Token() {
		t.Fatalf("failed takes moved the fence: %d -> %d", h.Token(), l.Fence)
	}
}

func TestInspectMissingKey(t *testing.T) {
	db, opt := setup(t)
	l, err := pgleaselock.NewFactory(db, opt).Inspect(ctx, "never")
	if err != nil {
		t.Fatal(err)
	}
	if l.Exists || l.Fence != 0 || l.Held {
		t.Fatalf("got %+v, want empty", l)
	}
}

// Expiry, takeover, stale holder -------------------------------------

func TestStaleHolderRefusedInTx(t *testing.T) {
	db, opt := setup(t)
	clk := newFakeClock()
	f := pgleaselock.NewFactory(db, opt, pgleaselock.WithClock(clk.Now), pgleaselock.WithTTL(time.Minute))

	a, err := f.Acquire(ctx, "export")
	if err != nil {
		t.Fatal(err)
	}

	// Expired but not yet taken: the fence is still a's.
	clk.Advance(2 * time.Minute)
	tx, _ := db.BeginTx(ctx, nil)
	err = a.VerifyTx(ctx, tx)
	_ = tx.Rollback()
	if !errors.Is(err, pgleaselock.ErrLeaseExpired) {
		t.Fatalf("expired lease: got %v, want ErrLeaseExpired", err)
	}
	select {
	case <-a.Lost():
	default:
		t.Fatal("Lost() should be closed after VerifyTx found the lease expired")
	}

	// b takes over with fence+1.
	b, err := f.Acquire(ctx, "export")
	if err != nil {
		t.Fatalf("takeover: %v", err)
	}
	if b.Token() != a.Token()+1 {
		t.Fatalf("takeover fence: got %d, want %d", b.Token(), a.Token()+1)
	}

	// a, the stale holder, is refused inside its transaction.
	tx, _ = db.BeginTx(ctx, nil)
	err = a.VerifyTx(ctx, tx)
	_ = tx.Rollback()
	var le *pgleaselock.LeaseError
	if !errors.Is(err, pgleaselock.ErrLockLost) || !errors.As(err, &le) {
		t.Fatalf("stale holder: got %v, want *LeaseError wrapping ErrLockLost", err)
	}
	if le.Fence != a.Token() || le.CurrentFence != b.Token() || le.Key != "export" {
		t.Fatalf("LeaseError details: %+v", le)
	}
	// The same check by key and fence only.
	tx, _ = db.BeginTx(ctx, nil)
	if err := f.VerifyTx(ctx, tx, "export", a.Token()); !errors.Is(err, pgleaselock.ErrLockLost) {
		t.Fatalf("Factory.VerifyTx stale: got %v", err)
	}
	_ = tx.Rollback()

	// b's write commits.
	tx, _ = db.BeginTx(ctx, nil)
	if err := b.VerifyTx(ctx, tx); err != nil {
		t.Fatalf("current holder VerifyTx: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	// a can neither extend nor release b's lease.
	if err := a.Extend(ctx); !errors.Is(err, pgleaselock.ErrLockLost) {
		t.Fatalf("stale Extend: got %v, want ErrLockLost", err)
	}
	if err := a.Release(); !errors.Is(err, pgleaselock.ErrLockLost) {
		t.Fatalf("stale Release: got %v, want ErrLockLost", err)
	}
	if l, _ := f.Inspect(ctx, "export"); !l.Held || l.Fence != b.Token() {
		t.Fatalf("b's lease must survive a's release: %+v", l)
	}
	_ = b.Release()
}

func TestExpiryAndTakeoverDatabaseClock(t *testing.T) {
	db, opt := setup(t)
	f := pgleaselock.NewFactory(db, opt, pgleaselock.WithTTL(300*time.Millisecond))
	a, err := f.Acquire(ctx, "dbclock")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Acquire(ctx, "dbclock"); !errors.Is(err, pgleaselock.ErrLocked) {
		t.Fatalf("before expiry: got %v, want ErrLocked", err)
	}
	time.Sleep(450 * time.Millisecond)
	b, err := f.Acquire(ctx, "dbclock")
	if err != nil {
		t.Fatalf("after expiry: %v", err)
	}
	if b.Token() != a.Token()+1 {
		t.Fatalf("fence: got %d, want %d", b.Token(), a.Token()+1)
	}
	if err := a.Extend(ctx); !errors.Is(err, pgleaselock.ErrLockLost) {
		t.Fatalf("stale Extend: got %v", err)
	}
	_ = b.Release()
}

func TestExtend(t *testing.T) {
	db, opt := setup(t)
	clk := newFakeClock()
	f := pgleaselock.NewFactory(db, opt, pgleaselock.WithClock(clk.Now), pgleaselock.WithTTL(time.Minute))
	h, err := f.Acquire(ctx, "ext")
	if err != nil {
		t.Fatal(err)
	}
	first := h.ExpiresAt()
	clk.Advance(40 * time.Second)
	if err := h.Extend(ctx); err != nil {
		t.Fatalf("Extend: %v", err)
	}
	if got := h.ExpiresAt().Sub(first); got != 40*time.Second {
		t.Fatalf("Extend moved expiry by %v, want 40s", got)
	}
	clk.Advance(61 * time.Second)
	if err := h.Extend(ctx); !errors.Is(err, pgleaselock.ErrLeaseExpired) {
		t.Fatalf("Extend after expiry: got %v, want ErrLeaseExpired", err)
	}
	if err := h.Release(); !errors.Is(err, pgleaselock.ErrLeaseExpired) {
		t.Fatalf("Release after expiry: got %v, want ErrLeaseExpired", err)
	}
	if err := h.Extend(ctx); !errors.Is(err, pgleaselock.ErrReleased) {
		t.Fatalf("Extend after Release: got %v, want ErrReleased", err)
	}
	l, _ := f.Inspect(ctx, "ext")
	if l.Held || l.Fence != 1 {
		t.Fatalf("after release: %+v", l)
	}
}

// VerifyTx holds the lease row until the caller's transaction ends:
// even after the lease expires, nobody takes over before commit.
func TestVerifyTxBlocksTakeoverUntilCommit(t *testing.T) {
	db, opt := setup(t)
	f := pgleaselock.NewFactory(db, opt, pgleaselock.WithTTL(200*time.Millisecond))
	a, err := f.Acquire(ctx, "held")
	if err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.VerifyTx(ctx, tx); err != nil {
		t.Fatalf("VerifyTx: %v", err)
	}
	time.Sleep(300 * time.Millisecond) // lease has expired by now

	// The takeover neither waits nor succeeds while a's tx is open.
	start := time.Now()
	if _, err := f.Acquire(ctx, "held"); !errors.Is(err, pgleaselock.ErrLocked) {
		t.Fatalf("takeover during a's open tx: got %v, want ErrLocked", err)
	}
	if d := time.Since(start); d > 150*time.Millisecond {
		t.Fatalf("Acquire waited %v on the row lock; it must not wait", d)
	}
	if _, err := f.AcquireAll(ctx, []string{"held", "other"}); !errors.Is(err, pgleaselock.ErrLocked) {
		t.Fatalf("AcquireAll during a's open tx: got %v, want ErrLocked", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("a's commit: %v", err)
	}
	b, err := f.Acquire(ctx, "held")
	if err != nil {
		t.Fatalf("takeover after commit: %v", err)
	}
	_ = b.Release()
}

// AcquireAll -----------------------------------------------------------

func TestAcquireAllSortedAndAllOrNothing(t *testing.T) {
	db, opt := setup(t)
	f := pgleaselock.NewFactory(db, opt)

	g, err := f.AcquireAll(ctx, []string{"c", "a", "b", "a"})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(g.Keys(), ","); got != "a,b,c" {
		t.Fatalf("keys: got %s, want a,b,c", got)
	}
	tx, _ := db.BeginTx(ctx, nil)
	if err := g.VerifyTx(ctx, tx); err != nil {
		t.Fatalf("group VerifyTx: %v", err)
	}
	_ = tx.Commit()
	if err := g.Extend(ctx); err != nil {
		t.Fatalf("group Extend: %v", err)
	}
	if err := g.Release(); err != nil {
		t.Fatalf("group Release: %v", err)
	}

	// "y" is held: AcquireAll(x, y, z) takes nothing and moves no fence.
	hy, err := f.Acquire(ctx, "y")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.AcquireAll(ctx, []string{"z", "y", "x"}); !errors.Is(err, pgleaselock.ErrLocked) {
		t.Fatalf("got %v, want ErrLocked", err)
	}
	for _, k := range []string{"x", "z"} {
		if l, _ := f.Inspect(ctx, k); l.Exists || l.Held {
			t.Fatalf("%s must not be taken after a failed AcquireAll: %+v", k, l)
		}
	}
	if l, _ := f.Inspect(ctx, "y"); l.Fence != hy.Token() {
		t.Fatalf("y fence moved: %d -> %d", hy.Token(), l.Fence)
	}
	_ = hy.Release()

	if _, err := f.AcquireAll(ctx, nil); err == nil {
		t.Fatal("AcquireAll(nil) must fail")
	}
	if _, err := f.AcquireAll(ctx, []string{"a"}, pgleaselock.WithMaxConcurrent(2)); err == nil {
		t.Fatal("AcquireAll with semaphore must fail")
	}
}

// A refused Acquire names the held lease in a *LeaseError read by the
// same statement: key, current fence, expiry and owner.
func TestAcquireLockedReportsHeldLease(t *testing.T) {
	db, opt := setup(t)
	f := pgleaselock.NewFactory(db, opt)
	h, err := f.Acquire(ctx, "report", pgleaselock.WithOwner("worker-alice"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Release() }()

	_, err = f.Acquire(ctx, "report", pgleaselock.WithOwner("worker-bob"))
	if !errors.Is(err, pgleaselock.ErrLocked) {
		t.Fatalf("got %v, want ErrLocked", err)
	}
	var le *pgleaselock.LeaseError
	if !errors.As(err, &le) {
		t.Fatalf("got %T %v, want *LeaseError", err, err)
	}
	if le.Key != "report" || le.Fence != 0 || le.CurrentFence != h.Token() ||
		!le.ExpiresAt.Equal(h.ExpiresAt()) || le.Owner != "worker-alice" {
		t.Fatalf("LeaseError details: %+v, holder fence %d expires %v", le, h.Token(), h.ExpiresAt())
	}

	// The backend-agnostic adapter still maps to lock.ErrLocked.
	if _, err := f.AsLocker().Acquire(ctx, "report"); !errors.Is(err, lock.ErrLocked) {
		t.Fatalf("AsLocker: got %v, want lock.ErrLocked", err)
	}
}

// A refused AcquireAll names the first held key in sorted order, with
// its fence, expiry and owner.
func TestAcquireAllLockedReportsFirstHeldKey(t *testing.T) {
	db, opt := setup(t)
	f := pgleaselock.NewFactory(db, opt)
	hd, err := f.Acquire(ctx, "d", pgleaselock.WithOwner("worker-dave"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hd.Release() }()
	// Take "b" twice so its fence (2) differs from "d"'s (1).
	hb, err := f.Acquire(ctx, "b")
	if err != nil {
		t.Fatal(err)
	}
	_ = hb.Release()
	hb, err = f.Acquire(ctx, "b", pgleaselock.WithOwner("worker-bob"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hb.Release() }()

	_, err = f.AcquireAll(ctx, []string{"d", "c", "b", "a"})
	if !errors.Is(err, pgleaselock.ErrLocked) {
		t.Fatalf("got %v, want ErrLocked", err)
	}
	var le *pgleaselock.LeaseError
	if !errors.As(err, &le) {
		t.Fatalf("got %T %v, want *LeaseError", err, err)
	}
	if le.Key != "b" || le.CurrentFence != 2 || le.CurrentFence != hb.Token() ||
		!le.ExpiresAt.Equal(hb.ExpiresAt()) || le.Owner != "worker-bob" {
		t.Fatalf("LeaseError details: %+v, holder fence %d expires %v", le, hb.Token(), hb.ExpiresAt())
	}
}

// Two callers asking for overlapping key sets in opposite orders, each
// also verifying inside a transaction, never deadlock (Postgres would
// report SQLSTATE 40P01 if they did).
func TestAcquireAllNoDeadlock(t *testing.T) {
	db, opt := setup(t)
	f := pgleaselock.NewFactory(db, opt, pgleaselock.WithTTL(5*time.Second))
	orders := [][]string{{"k1", "k2", "k3", "k4"}, {"k4", "k3", "k2", "k1"}, {"k2", "k4", "k1", "k3"}}

	var wg sync.WaitGroup
	errs := make(chan error, 64)
	wins := make([]int, len(orders))
	for i, order := range orders {
		wg.Add(1)
		go func(i int, order []string) {
			defer wg.Done()
			for range 40 {
				g, err := f.AcquireAll(ctx, order)
				if errors.Is(err, pgleaselock.ErrLocked) {
					continue
				}
				if err != nil {
					errs <- fmt.Errorf("caller %d acquire: %w", i, err)
					return
				}
				wins[i]++
				tx, err := db.BeginTx(ctx, nil)
				if err != nil {
					errs <- err
					return
				}
				if err := g.VerifyTx(ctx, tx); err != nil {
					_ = tx.Rollback()
					errs <- fmt.Errorf("caller %d verify: %w", i, err)
					return
				}
				if err := tx.Commit(); err != nil {
					errs <- err
					return
				}
				if err := g.Release(); err != nil {
					errs <- fmt.Errorf("caller %d release: %w", i, err)
					return
				}
			}
		}(i, order)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	total := 0
	for _, w := range wins {
		total += w
	}
	if total == 0 {
		t.Fatal("no caller ever won; test did not exercise anything")
	}
}

// Pooler safety ---------------------------------------------------------

// No connection is held between calls: with a pool of one connection,
// several leases can be held while the same pool keeps serving other
// queries, and InUse is zero between calls.
func TestNoConnectionHeldBetweenCalls(t *testing.T) {
	db, opt := setup(t)
	db.SetMaxOpenConns(1)
	f := pgleaselock.NewFactory(db, opt)

	inUse := func(step string) {
		t.Helper()
		if n := db.Stats().InUse; n != 0 {
			t.Fatalf("%s: %d connection(s) in use, want 0", step, n)
		}
	}
	h1, err := f.Acquire(ctx, "p1")
	if err != nil {
		t.Fatal(err)
	}
	inUse("after Acquire p1")
	h2, err := f.Acquire(ctx, "p2")
	if err != nil {
		t.Fatalf("second lease on a 1-connection pool: %v", err)
	}
	inUse("after Acquire p2")
	g, err := f.AcquireAll(ctx, []string{"p3", "p4"})
	if err != nil {
		t.Fatal(err)
	}
	inUse("after AcquireAll")
	var one int
	if err := db.QueryRowContext(ctx, "SELECT 1").Scan(&one); err != nil {
		t.Fatalf("pool must still serve queries: %v", err)
	}
	if err := h1.Extend(ctx); err != nil {
		t.Fatal(err)
	}
	inUse("after Extend")
	tx, _ := db.BeginTx(ctx, nil)
	if err := h2.VerifyTx(ctx, tx); err != nil {
		t.Fatal(err)
	}
	_ = tx.Commit()
	inUse("after VerifyTx + Commit")
	for _, rel := range []func() error{h1.Release, h2.Release, g.Release} {
		if err := rel(); err != nil {
			t.Fatal(err)
		}
	}
	inUse("after Release")
}

// Auto-renew ------------------------------------------------------------

func TestAutoRenewKeepsLease(t *testing.T) {
	db, opt := setup(t)
	f := pgleaselock.NewFactory(db, opt,
		pgleaselock.WithTTL(300*time.Millisecond),
		pgleaselock.WithRenewInterval(80*time.Millisecond))
	h, err := f.Acquire(ctx, "renew")
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(800 * time.Millisecond)
	if _, err := f.Acquire(ctx, "renew"); !errors.Is(err, pgleaselock.ErrLocked) {
		t.Fatalf("auto-renewed lease must still be held: got %v", err)
	}
	if err := h.Release(); err != nil {
		t.Fatalf("Release: %v", err)
	}
	if l, _ := f.Inspect(ctx, "renew"); l.Held {
		t.Fatal("released lease still held; renew loop kept running?")
	}
}

func TestAutoRenewReportsLoss(t *testing.T) {
	db, opt := setup(t)
	clk := newFakeClock()
	f := pgleaselock.NewFactory(db, opt, pgleaselock.WithClock(clk.Now), pgleaselock.WithTTL(time.Minute))
	h, err := f.Acquire(ctx, "loss", pgleaselock.WithRenewInterval(20*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	clk.Advance(2 * time.Minute)
	b, err := f.Acquire(ctx, "loss")
	if err != nil {
		t.Fatalf("takeover: %v", err)
	}
	select {
	case <-h.Lost():
	case <-time.After(2 * time.Second):
		t.Fatal("Lost() not closed after takeover")
	}
	if !errors.Is(h.Err(), pgleaselock.ErrLockLost) {
		t.Fatalf("Err: got %v, want ErrLockLost", h.Err())
	}
	_ = h.Release()
	_ = b.Release()
}

// Semaphore, settings, migrate ------------------------------------------

func TestSemaphore(t *testing.T) {
	db, opt := setup(t)
	f := pgleaselock.NewFactory(db, opt, pgleaselock.WithMaxConcurrent(2))
	h1, err := f.Acquire(ctx, "sem")
	if err != nil {
		t.Fatal(err)
	}
	h2, err := f.Acquire(ctx, "sem")
	if err != nil {
		t.Fatal(err)
	}
	if h1.Key() == h2.Key() {
		t.Fatalf("slots must differ: %s", h1.Key())
	}
	if _, err := f.Acquire(ctx, "sem"); !errors.Is(err, pgleaselock.ErrLocked) {
		t.Fatalf("third: got %v, want ErrLocked", err)
	}
	_ = h1.Release()
	_ = h2.Release()
}

func TestMigrateIdempotentAndSchemaQualified(t *testing.T) {
	db := openDB(t)
	if _, err := db.Exec(`CREATE SCHEMA IF NOT EXISTS pgleaselock_test`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = db.Exec(`DROP SCHEMA IF EXISTS pgleaselock_test CASCADE`) })
	f := pgleaselock.NewFactory(db, pgleaselock.WithTable("pgleaselock_test.leases"))
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := f.Migrate(ctx); err != nil {
				t.Errorf("concurrent Migrate: %v", err)
			}
		}()
	}
	wg.Wait()
	if err := f.Migrate(ctx); err != nil {
		t.Fatalf("Migrate again: %v", err)
	}
	h, err := f.Acquire(ctx, "q")
	if err != nil {
		t.Fatal(err)
	}
	_ = h.Release()
}

func TestOwnerAndTraceStored(t *testing.T) {
	db, opt := setup(t)
	f := pgleaselock.NewFactory(db, opt,
		pgleaselock.WithOwner("worker-alice"),
		pgleaselock.WithTraceIDExtractor(func(context.Context) string { return "t-123" }))
	h, err := f.Acquire(ctx, "own")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Release() }()
	l, _ := f.Inspect(ctx, "own")
	if l.Owner != "worker-alice|trace:t-123" {
		t.Fatalf("owner: %q", l.Owner)
	}
}
