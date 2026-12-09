package pgleaselock_test

// Simulation test: a seeded, replayable run of random operations by
// several workers against one lease, checked after every step against a
// small in-memory model of what the lease row must be.
//
// Each seed plays one "bad day": workers acquire, extend, release (also
// with an already-ended context), write under VerifyTx, crash without
// releasing, and the clock jumps forward by small steps, to the exact
// expiry instant, or past the TTL. The real pgleaselock code runs
// against a real Postgres; only time is faked (WithClock), so a seed
// replays the same sequence every time.
//
// After every operation the test checks:
//
//   - the operation's result is the one the model predicts (taken or
//     ErrLocked, nil / ErrLockLost / ErrLeaseExpired),
//   - the row read back with Inspect equals the model,
//   - fences handed out by Acquire only ever go up,
//   - fences of committed protected writes never go back,
//   - a write whose VerifyTx passed commits even when the lease expires
//     while its transaction is open, and nobody can take the lease over
//     until it commits.
//
// Defaults are small enough for the normal test run. Knobs:
//
//	PGLEASELOCK_SIM_SEEDS=2000   number of seeds (default 40, 5 with -short)
//	PGLEASELOCK_SIM_STEPS=500    operations per seed (default 150)
//	PGLEASELOCK_SIM_SEED=1234    replay one seed only
//
// A failure prints the seed, the step and the operations that led to
// it; PGLEASELOCK_SIM_SEED replays exactly that run.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ubgo/lock/pgleaselock"
)

const (
	simWorkers      = 3
	simTTL          = 10 * time.Second
	simSeedsDefault = 40
	simSeedsShort   = 5
	simStepsDefault = 150

	envSimSeeds = "PGLEASELOCK_SIM_SEEDS"
	envSimSteps = "PGLEASELOCK_SIM_STEPS"
	envSimSeed  = "PGLEASELOCK_SIM_SEED"
)

// simLease is the model of one lease row. A zero expiresAt on an
// existing row means released.
type simLease struct {
	exists    bool
	fence     uint64
	expiresAt time.Time
}

// live reports whether the lease is held at now. At the exact expiry
// instant the lease is no longer live (the library takes over when
// expires_at <= now).
func (m simLease) live(now time.Time) bool {
	return m.exists && !m.expiresAt.IsZero() && m.expiresAt.After(now)
}

// verdict is what Extend, VerifyTx and Release must report for a
// holder with fence at now.
func (m simLease) verdict(fence uint64, now time.Time) error {
	switch {
	case !m.exists || m.fence != fence:
		return pgleaselock.ErrLockLost
	case !m.live(now):
		return pgleaselock.ErrLeaseExpired
	}
	return nil
}

// sim is one seeded run.
type sim struct {
	t          *testing.T
	db         *sql.DB
	f          *pgleaselock.Factory
	clock      *fakeClock
	rng        *rand.Rand
	seed       uint64
	key        string
	writeTable string

	model       simLease
	holders     [simWorkers]*pgleaselock.Holder
	lastFence   uint64 // highest fence Acquire has returned
	lastWritten uint64 // fence of the last committed protected write
	history     []string
}

func TestSimulation(t *testing.T) {
	db, tableOpt := setup(t)

	writeTable := "simwrites_" + strconv.FormatInt(time.Now().UnixNano(), 36)
	if _, err := db.Exec(`CREATE TABLE "` + writeTable + `" (
		id     bigserial PRIMARY KEY,
		key    text   NOT NULL,
		worker int    NOT NULL,
		fence  bigint NOT NULL
	)`); err != nil {
		t.Fatalf("create write table: %v", err)
	}
	t.Cleanup(func() { _, _ = db.Exec(`DROP TABLE IF EXISTS "` + writeTable + `"`) })

	steps := envInt(t, envSimSteps, simStepsDefault)
	for _, seed := range simSeeds(t) {
		clock := newFakeClock()
		s := &sim{
			t:          t,
			db:         db,
			f:          pgleaselock.NewFactory(db, tableOpt, pgleaselock.WithTTL(simTTL), pgleaselock.WithClock(clock.Now)),
			clock:      clock,
			rng:        rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15)),
			seed:       seed,
			key:        fmt.Sprintf("sim-%d", seed),
			writeTable: writeTable,
		}
		for i := 0; i < steps; i++ {
			s.step()
			s.checkRow()
		}
		s.checkWriteLog()
		s.releaseAll()
	}
}

// simSeeds returns the seeds to run: one replayed seed, or 1..n.
func simSeeds(t *testing.T) []uint64 {
	t.Helper()
	if v := os.Getenv(envSimSeed); v != "" {
		seed, err := strconv.ParseUint(v, 10, 64)
		if err != nil {
			t.Fatalf("%s=%q: %v", envSimSeed, v, err)
		}
		return []uint64{seed}
	}
	def := simSeedsDefault
	if testing.Short() {
		def = simSeedsShort
	}
	n := envInt(t, envSimSeeds, def)
	seeds := make([]uint64, n)
	for i := range seeds {
		seeds[i] = uint64(i + 1) //nolint:gosec // small positive loop index
	}
	return seeds
}

func envInt(t *testing.T, name string, def int) int {
	t.Helper()
	v := os.Getenv(name)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		t.Fatalf("%s=%q: want a positive integer", name, v)
	}
	return n
}

// step picks one operation for one random worker. Operations that need
// a holder fall back to Acquire when the worker has none, and Acquire
// falls back to a write when it already holds one, so every step does
// something.
func (s *sim) step() {
	w := s.rng.IntN(simWorkers)
	h := s.holders[w]
	switch op := s.rng.IntN(12); {
	case op <= 1:
		if h != nil {
			s.write(w, h)
			return
		}
		s.acquire(w)
	case h == nil:
		if op >= 9 {
			s.advance()
			return
		}
		s.acquire(w)
	case op == 2:
		s.extend(w, h)
	case op == 3:
		s.release(w, h, false)
	case op == 4:
		s.release(w, h, true)
	case op <= 6:
		s.write(w, h)
	case op == 7:
		s.writeWhileExpiring(w, h)
	case op == 8:
		s.crash(w)
	default:
		s.advance()
	}
}

func (s *sim) acquire(w int) {
	now := s.clock.Now()
	h, err := s.f.Acquire(ctx, s.key)
	s.logf("w%d Acquire at %s -> %s", w, s.at(now), result(h, err))

	if s.model.live(now) {
		var le *pgleaselock.LeaseError
		if !errors.Is(err, pgleaselock.ErrLocked) || !errors.As(err, &le) {
			s.failf("Acquire of a live lease: got %v, want ErrLocked", err)
		}
		if le.CurrentFence != s.model.fence || !le.ExpiresAt.Equal(s.model.expiresAt) {
			s.failf("ErrLocked names fence %d expiring %s, want fence %d expiring %s",
				le.CurrentFence, s.at(le.ExpiresAt), s.model.fence, s.at(s.model.expiresAt))
		}
		return
	}
	if err != nil {
		s.failf("Acquire of a free lease: %v", err)
	}
	wantFence := s.model.fence + 1
	wantExpiry := now.Add(simTTL)
	if h.Token() != wantFence {
		s.failf("Acquire fence %d, want %d", h.Token(), wantFence)
	}
	if h.Token() <= s.lastFence {
		s.failf("fence did not rise: got %d after %d", h.Token(), s.lastFence)
	}
	if !h.ExpiresAt().Equal(wantExpiry) {
		s.failf("Acquire expiry %s, want %s", s.at(h.ExpiresAt()), s.at(wantExpiry))
	}
	s.model = simLease{exists: true, fence: wantFence, expiresAt: wantExpiry}
	s.lastFence = wantFence
	s.holders[w] = h
}

func (s *sim) extend(w int, h *pgleaselock.Holder) {
	now := s.clock.Now()
	want := s.model.verdict(h.Token(), now)
	err := h.Extend(ctx)
	s.logf("w%d Extend fence %d at %s -> %v", w, h.Token(), s.at(now), errText(err))
	s.expect("Extend", err, want)
	if want == nil {
		s.model.expiresAt = now.Add(simTTL)
		if !h.ExpiresAt().Equal(s.model.expiresAt) {
			s.failf("Holder.ExpiresAt %s after Extend, want %s", s.at(h.ExpiresAt()), s.at(s.model.expiresAt))
		}
		return
	}
	s.expectLost(h, want)
}

// release ends the holder's lease. With doneCtx it uses a context that
// has already ended, which must still release (the release rule).
func (s *sim) release(w int, h *pgleaselock.Holder, doneCtx bool) {
	now := s.clock.Now()
	want := s.model.verdict(h.Token(), now)
	var err error
	if doneCtx {
		c, cancel := context.WithCancel(ctx)
		cancel()
		err = h.ReleaseContext(c)
	} else {
		err = h.Release()
	}
	s.logf("w%d Release(doneCtx=%v) fence %d at %s -> %v", w, doneCtx, h.Token(), s.at(now), errText(err))
	s.expect("Release", err, want)
	if s.model.exists && s.model.fence == h.Token() {
		s.model.expiresAt = time.Time{}
	}
	if err := h.Release(); err != nil {
		s.failf("second Release must be a no-op, got %v", err)
	}
	if err := h.Extend(ctx); !errors.Is(err, pgleaselock.ErrReleased) {
		s.failf("Extend after Release: got %v, want ErrReleased", err)
	}
	s.holders[w] = nil
}

// write is the protected work: VerifyTx, then a write in the same
// transaction, committed only when VerifyTx passed.
func (s *sim) write(w int, h *pgleaselock.Holder) {
	now := s.clock.Now()
	want := s.model.verdict(h.Token(), now)
	tx := s.begin()
	err := h.VerifyTx(ctx, tx)
	s.logf("w%d VerifyTx fence %d at %s -> %v", w, h.Token(), s.at(now), errText(err))
	s.expect("VerifyTx", err, want)
	if err != nil {
		_ = tx.Rollback()
		s.expectLost(h, want)
		return
	}
	s.commitWrite(tx, w, h.Token())
}

// writeWhileExpiring opens a protected write, lets the clock run past
// the lease's expiry while the transaction is still open, and checks
// that nobody can take the lease over until the write commits.
func (s *sim) writeWhileExpiring(w int, h *pgleaselock.Holder) {
	now := s.clock.Now()
	if s.model.verdict(h.Token(), now) != nil {
		s.write(w, h) // nothing to hold open: plain write, expected to be refused
		return
	}
	tx := s.begin()
	if err := h.VerifyTx(ctx, tx); err != nil {
		_ = tx.Rollback()
		s.failf("VerifyTx of a live lease: %v", err)
	}
	s.clock.Advance(simTTL + time.Second)
	later := s.clock.Now()
	other, err := s.f.Acquire(ctx, s.key)
	s.logf("w%d VerifyTx fence %d, clock -> %s, takeover during the tx -> %s",
		w, h.Token(), s.at(later), result(other, err))
	if !errors.Is(err, pgleaselock.ErrLocked) {
		if other != nil {
			_ = other.Release()
		}
		_ = tx.Rollback()
		s.failf("takeover while a VerifyTx transaction is open: got %v, want ErrLocked", err)
	}
	s.commitWrite(tx, w, h.Token())
}

// crash drops the worker's holder without releasing, like a process
// that died. The row keeps its lease until it expires.
func (s *sim) crash(w int) {
	s.logf("w%d crashes holding fence %d", w, s.holders[w].Token())
	s.holders[w] = nil
}

// advance moves the clock: a little, to the exact expiry instant, or
// past the TTL.
func (s *sim) advance() {
	now := s.clock.Now()
	var d time.Duration
	switch s.rng.IntN(3) {
	case 0:
		d = time.Duration(s.rng.IntN(2000)) * time.Millisecond
	case 1:
		if s.model.live(now) {
			d = s.model.expiresAt.Sub(now)
		}
	default:
		d = time.Duration(s.rng.IntN(int(2*simTTL/time.Millisecond))) * time.Millisecond
	}
	s.clock.Advance(d)
	s.logf("clock +%s -> %s", d, s.at(s.clock.Now()))
}

func (s *sim) begin() *sql.Tx {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		s.failf("begin: %v", err)
	}
	return tx
}

// commitWrite records the protected write and commits it.
func (s *sim) commitWrite(tx *sql.Tx, w int, fence uint64) {
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO "`+s.writeTable+`" (key, worker, fence) VALUES ($1, $2, $3)`,
		s.key, w, int64(fence)); err != nil { //nolint:gosec // fence fits bigint
		_ = tx.Rollback()
		s.failf("protected write: %v", err)
	}
	if err := tx.Commit(); err != nil {
		s.failf("commit protected write: %v", err)
	}
	if fence < s.lastWritten {
		s.failf("protected write with fence %d after a write with fence %d", fence, s.lastWritten)
	}
	s.lastWritten = fence
}

// checkRow compares the row read back with Inspect to the model.
func (s *sim) checkRow() {
	now := s.clock.Now()
	got, err := s.f.Inspect(ctx, s.key)
	if err != nil {
		s.failf("Inspect: %v", err)
	}
	m := s.model
	if got.Exists != m.exists || got.Fence != m.fence || got.Held != m.live(now) || !got.ExpiresAt.Equal(m.expiresAt) {
		s.failf("row = {exists %v fence %d held %v expires %s}, model = {exists %v fence %d held %v expires %s}",
			got.Exists, got.Fence, got.Held, s.at(got.ExpiresAt),
			m.exists, m.fence, m.live(now), s.at(m.expiresAt))
	}
}

// checkWriteLog reads the committed writes back from Postgres and
// checks their fences never go back: the storage-side view of the
// fencing guarantee.
func (s *sim) checkWriteLog() {
	rows, err := s.db.QueryContext(ctx,
		`SELECT worker, fence FROM "`+s.writeTable+`" WHERE key = $1 ORDER BY id`, s.key)
	if err != nil {
		s.failf("read write log: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var prev int64
	for rows.Next() {
		var worker int
		var fence int64
		if err := rows.Scan(&worker, &fence); err != nil {
			s.failf("scan write log: %v", err)
		}
		if fence < prev {
			s.failf("write log: w%d wrote with fence %d after fence %d", worker, fence, prev)
		}
		prev = fence
	}
	if err := rows.Err(); err != nil {
		s.failf("read write log: %v", err)
	}
}

// releaseAll releases the holders still open at the end of a seed. Their
// outcome is not checked: the run's checks already passed.
func (s *sim) releaseAll() {
	for w, h := range s.holders {
		if h != nil {
			_ = h.Release()
			s.holders[w] = nil
		}
	}
}

// expect checks err against the model's verdict (nil, ErrLockLost or
// ErrLeaseExpired).
func (s *sim) expect(op string, err, want error) {
	if want == nil {
		if err != nil {
			s.failf("%s: got %v, want nil", op, err)
		}
		return
	}
	if !errors.Is(err, want) {
		s.failf("%s: got %v, want %v", op, err, want)
	}
}

// expectLost checks that a holder that was told about a loss reports it
// on Lost and Err.
func (s *sim) expectLost(h *pgleaselock.Holder, want error) {
	select {
	case <-h.Lost():
	default:
		s.failf("Lost() not closed after %v", want)
	}
	if h.Err() == nil {
		s.failf("Err() is nil after %v", want)
	}
}

func (s *sim) logf(format string, args ...any) {
	s.history = append(s.history, fmt.Sprintf(format, args...))
}

func (s *sim) failf(format string, args ...any) {
	s.t.Helper()
	const tail = 40
	h := s.history
	if len(h) > tail {
		h = h[len(h)-tail:]
	}
	s.t.Fatalf("seed %d, step %d: %s\nlast operations:\n  %s\nreplay: %s=%d go test -run TestSimulation",
		s.seed, len(s.history), fmt.Sprintf(format, args...), strings.Join(h, "\n  "), envSimSeed, s.seed)
}

// at prints a time as an offset from the fake clock's start, or "-".
func (s *sim) at(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return "t+" + t.Sub(newFakeClock().Now()).String()
}

func result(h *pgleaselock.Holder, err error) string {
	if err != nil {
		return errText(err)
	}
	return fmt.Sprintf("fence %d until %s", h.Token(), h.ExpiresAt().UTC().Format("15:04:05.000"))
}

func errText(err error) string {
	if err == nil {
		return "ok"
	}
	return err.Error()
}
