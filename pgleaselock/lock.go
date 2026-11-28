package pgleaselock

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"time"
)

// Lock is a single-name lease. Construct one via [New].
type Lock struct {
	db   *sql.DB
	name string
	cfg  config
}

// New returns a [Lock] for name backed by db. db is the application's
// own *sql.DB, opened with any Postgres driver; the lease table must
// exist (see [Migrate]).
func New(db *sql.DB, name string, opts ...Option) *Lock {
	return &Lock{db: db, name: name, cfg: applyOptions(defaultConfig(), opts)}
}

// Name returns the lock name.
func (l *Lock) Name() string { return l.name }

// Acquire takes the lease. It returns a [Holder] on success,
// [ErrLocked] when another holder's lease is live (as a *LeaseError
// naming the held key, its fence, expiry and owner), or any error from
// the database.
func (l *Lock) Acquire(ctx context.Context, opts ...Option) (*Holder, error) {
	return acquire(ctx, l.db, l.name, applyOptions(l.cfg, opts))
}

// WithLock acquires l, runs fn, releases. fn's error is returned; the
// release error only when fn returned nil.
func WithLock(ctx context.Context, l *Lock, fn func(context.Context) error, opts ...Option) (err error) {
	h, err := l.Acquire(ctx, opts...)
	if err != nil {
		return err
	}
	defer func() {
		if relErr := h.ReleaseContext(ctx); err == nil {
			err = relErr
		}
	}()
	return fn(ctx)
}

// Migrate creates the lease table if it does not exist. It is
// idempotent and safe to run from many processes at once (it takes a
// transaction-scoped advisory lock while creating). Only [WithTable]
// matters among opts. The schema of a schema-qualified table must
// already exist.
func Migrate(ctx context.Context, db *sql.DB, opts ...Option) (err error) {
	cfg := applyOptions(defaultConfig(), opts)
	table, err := quoteTable(cfg.table)
	if err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("pgleaselock: migrate: begin: %w", err)
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()
	if _, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtext($1))", "pgleaselock:migrate:"+cfg.table); err != nil {
		return fmt.Errorf("pgleaselock: migrate: lock: %w", err)
	}
	if _, err = tx.ExecContext(ctx, fmt.Sprintf(createTableSQL, table)); err != nil {
		return fmt.Errorf("pgleaselock: migrate: create table: %w", err)
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("pgleaselock: migrate: commit: %w", err)
	}
	return nil
}

// isLocked reports whether err is (or wraps) ErrLocked.
func isLocked(err error) bool { return errors.Is(err, ErrLocked) }

// takeRow runs the acquire statement for key on q (the pool or a
// transaction). When a live lease exists it returns a *LeaseError
// wrapping ErrLocked that describes the held row, as read by the same
// statement.
func takeRow(ctx context.Context, q queryer, table, key, owner string, cfg config) (uint64, time.Time, error) {
	var (
		taken     bool
		fence     sql.NullInt64
		expiresAt sql.NullTime
		heldBy    sql.NullString
	)
	err := q.QueryRowContext(ctx, fmt.Sprintf(acquireSQL, table, clockExpr("$4")),
		key, owner, cfg.ttl.Microseconds(), cfg.now()).Scan(&taken, &fence, &expiresAt, &heldBy)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		// Not expected (the refused branch always returns a row), but
		// still a refusal, not a failure.
		return 0, time.Time{}, &LeaseError{Key: key, Err: ErrLocked}
	case err != nil:
		return 0, time.Time{}, fmt.Errorf("pgleaselock: acquire %q: %w", key, err)
	case !taken:
		return 0, time.Time{}, &LeaseError{
			Key:          key,
			CurrentFence: uint64(fence.Int64), //nolint:gosec // fence is CHECK (fence > 0); 0 when NULL
			ExpiresAt:    expiresAt.Time,
			Owner:        heldBy.String,
			Err:          ErrLocked,
		}
	}
	return uint64(fence.Int64), expiresAt.Time, nil //nolint:gosec // fence is CHECK (fence > 0)
}

// ownerFor is the owner column value, with the trace ID when one is
// configured.
func ownerFor(cfg config, traceID string) string {
	if traceID == "" {
		return cfg.owner
	}
	return cfg.owner + "|trace:" + traceID
}

// acquire is the shared worker behind Lock.Acquire and Factory.Acquire.
func acquire(ctx context.Context, db *sql.DB, name string, cfg config) (h *Holder, err error) {
	start := time.Now()
	traceID := cfg.observe.extractTraceID(ctx)
	ctx, finishSpan := cfg.observe.startSpan(ctx, "pgleaselock.Acquire")
	defer func() {
		finishSpan(err)
		outcome := outcomeFor(err)
		cfg.observe.recordAcquire(name, outcome, time.Since(start), traceID, err)
		if outcome == OutcomeAcquired {
			cfg.observe.recordActive(name, +1)
		}
	}()

	if err = cfg.validate(); err != nil {
		return nil, err
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	table, _ := quoteTable(cfg.table) // validated above
	owner := ownerFor(cfg, traceID)

	var firstLocked error // slot 0's refusal, reported when every slot is held
	for slot := 0; slot < cfg.maxConcurrent; slot++ {
		key := slotKey(name, slot, cfg.maxConcurrent)
		fence, expiresAt, terr := takeRow(ctx, db, table, key, owner, cfg)
		if isLocked(terr) {
			if firstLocked == nil {
				firstLocked = terr
			}
			continue
		}
		if terr != nil {
			return nil, terr
		}
		h = newHolder(db, cfg, table, name, key, fence, expiresAt)
		h.startRenew()
		return h, nil
	}
	return nil, firstLocked
}

// sortedKeys returns names sorted and without duplicates.
func sortedKeys(names []string) []string {
	keys := append([]string(nil), names...)
	sort.Strings(keys)
	out := keys[:0]
	for i, k := range keys {
		if i == 0 || k != keys[i-1] {
			out = append(out, k)
		}
	}
	return out
}

// acquireAll takes every name in one transaction, in sorted order, all
// or nothing.
func acquireAll(ctx context.Context, db *sql.DB, names []string, cfg config) (g *Group, err error) {
	if err = cfg.validate(); err != nil {
		return nil, err
	}
	if cfg.maxConcurrent > 1 {
		return nil, errors.New("pgleaselock: AcquireAll does not support WithMaxConcurrent > 1")
	}
	keys := sortedKeys(names)
	if len(keys) == 0 {
		return nil, errors.New("pgleaselock: AcquireAll needs at least one name")
	}

	start := time.Now()
	traceID := cfg.observe.extractTraceID(ctx)
	ctx, finishSpan := cfg.observe.startSpan(ctx, "pgleaselock.AcquireAll")
	defer func() { finishSpan(err) }()

	table, _ := quoteTable(cfg.table) // validated above
	owner := ownerFor(cfg, traceID)

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("pgleaselock: acquire all: begin: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()

	type taken struct {
		fence     uint64
		expiresAt time.Time
	}
	got := make([]taken, len(keys))
	for i, key := range keys {
		fence, expiresAt, terr := takeRow(ctx, tx, table, key, owner, cfg)
		if terr != nil {
			cfg.observe.recordAcquire(key, outcomeFor(terr), time.Since(start), traceID, terr)
			return nil, terr // a *LeaseError naming key when it is held
		}
		got[i] = taken{fence: fence, expiresAt: expiresAt}
	}
	if err = tx.Commit(); err != nil {
		return nil, fmt.Errorf("pgleaselock: acquire all: commit: %w", err)
	}
	committed = true

	g = &Group{lost: make(chan struct{})}
	for i, key := range keys {
		cfg.observe.recordAcquire(key, OutcomeAcquired, time.Since(start), traceID, nil)
		cfg.observe.recordActive(key, +1)
		h := newHolder(db, cfg, table, key, key, got[i].fence, got[i].expiresAt)
		h.startRenew()
		g.holders = append(g.holders, h)
	}
	return g, nil
}
