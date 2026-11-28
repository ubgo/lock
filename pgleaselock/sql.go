package pgleaselock

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// identRe is a plain, unquoted-safe SQL identifier.
var identRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// quoteTable validates name ("table" or "schema.table") and returns it
// double-quoted for use in SQL text. Table names cannot be bound as
// parameters, so this validation is what keeps them out of injection's
// way.
func quoteTable(name string) (string, error) {
	parts := strings.Split(name, ".")
	if len(parts) > 2 {
		return "", fmt.Errorf("pgleaselock: invalid table name %q: at most schema.table", name)
	}
	quoted := make([]string, len(parts))
	for i, p := range parts {
		if len(p) > 63 || !identRe.MatchString(p) {
			return "", fmt.Errorf("pgleaselock: invalid table name %q: each part must match %s and be at most 63 bytes", name, identRe)
		}
		quoted[i] = `"` + p + `"`
	}
	return strings.Join(quoted, "."), nil
}

// queryer is the part of *sql.DB and *sql.Tx the statements need.
type queryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// clockExpr is the "now" every statement uses: the injected clock when
// one is passed as the parameter, else the database clock. It is
// evaluated once per statement through the clk CTE.
func clockExpr(param string) string {
	return "COALESCE(" + param + "::timestamptz, clock_timestamp())"
}

const createTableSQL = `CREATE TABLE IF NOT EXISTS %s (
	name        text        PRIMARY KEY,
	fence       bigint      NOT NULL CHECK (fence > 0),
	owner       text        NOT NULL DEFAULT '',
	expires_at  timestamptz,
	acquired_at timestamptz NOT NULL,
	updated_at  timestamptz NOT NULL
)`

// acquireSQL takes the row over when the previous lease is released
// (expires_at NULL) or expired, raising the fence by one, or inserts it
// with fence 1 when the key is new. It returns one row: taken = true
// with the new fence and expiry, or taken = false when the lease is
// live or its row is locked by another transaction (a VerifyTx in
// progress): ErrLocked. The refused row carries the held lease's
// fence, expiry and owner, read by this same statement (a plain MVCC
// read, which neither waits for nor takes a row lock), so the caller
// can name the holder without a second round trip that could race
// with its release. They are NULL when no row is visible to the
// statement (a first insert of the key still in flight elsewhere).
//
// The existing row is locked with FOR UPDATE SKIP LOCKED, so Acquire
// never waits for another transaction's row lock. That matters beyond
// latency: a waiting statement whose caller gave up (context cancelled,
// connection dropped) can keep waiting on the server and take the
// lease after the caller is gone. The only wait left is on another
// transaction's in-flight first insert of the same new key.
// $1 key, $2 owner, $3 ttl in microseconds, $4 injected now or NULL.
const acquireSQL = `WITH clk AS (SELECT %[2]s AS now),
cur AS (SELECT name FROM %[1]s WHERE name = $1 FOR UPDATE SKIP LOCKED),
upd AS (
  UPDATE %[1]s AS l
  SET fence = l.fence + 1,
      owner = $2,
      expires_at = clk.now + $3::bigint * interval '1 microsecond',
      acquired_at = clk.now,
      updated_at = clk.now
  FROM cur, clk
  WHERE l.name = cur.name AND (l.expires_at IS NULL OR l.expires_at <= clk.now)
  RETURNING l.fence, l.expires_at
),
ins AS (
  INSERT INTO %[1]s (name, fence, owner, expires_at, acquired_at, updated_at)
  SELECT $1, 1, $2, clk.now + $3::bigint * interval '1 microsecond', clk.now, clk.now
  FROM clk
  WHERE NOT EXISTS (SELECT 1 FROM %[1]s WHERE name = $1)
  ON CONFLICT (name) DO NOTHING
  RETURNING fence, expires_at
)
SELECT true AS taken, fence, expires_at, NULL::text AS owner FROM upd
UNION ALL
SELECT true, fence, expires_at, NULL::text FROM ins
UNION ALL
SELECT false, h.fence, h.expires_at, h.owner
FROM clk LEFT JOIN %[1]s AS h ON h.name = $1
WHERE NOT EXISTS (SELECT 1 FROM upd) AND NOT EXISTS (SELECT 1 FROM ins)`

// extendSQL pushes expires_at forward while the fence is ours and the
// lease is live. $1 key, $2 fence, $3 ttl µs, $4 now or NULL.
const extendSQL = `WITH clk AS (SELECT %[2]s AS now)
UPDATE %[1]s AS l
SET expires_at = clk.now + $3::bigint * interval '1 microsecond', updated_at = clk.now
FROM clk
WHERE l.name = $1 AND l.fence = $2 AND l.expires_at > clk.now
RETURNING l.expires_at`

// releaseSQL ends the lease (expires_at NULL) while keeping the row and
// its fence. It returns whether the lease was still live at release.
// No row returned means the fence moved: ErrLockLost.
// $1 key, $2 fence, $3 now or NULL.
const releaseSQL = `WITH clk AS (SELECT %[2]s AS now),
cur AS (SELECT expires_at FROM %[1]s WHERE name = $1 AND fence = $2 FOR UPDATE)
UPDATE %[1]s AS l
SET expires_at = NULL, updated_at = clk.now
FROM clk, cur
WHERE l.name = $1 AND l.fence = $2
RETURNING (cur.expires_at IS NOT NULL AND cur.expires_at > clk.now)`

// stateSQL reads the row. $1 key, $2 now or NULL.
const stateSQL = `SELECT l.fence, l.owner, l.expires_at, l.acquired_at, clk.now
FROM (SELECT %[2]s AS now) clk
LEFT JOIN %[1]s l ON l.name = $1`

// verifySQL reads the row and locks it FOR SHARE for the rest of the
// caller's transaction. $1 key, $2 now or NULL.
const verifySQL = `SELECT fence, expires_at, %[2]s FROM %[1]s WHERE name = $1 FOR SHARE`

// rowState is what one lease row says at one moment.
type rowState struct {
	exists     bool
	fence      uint64
	owner      string
	expiresAt  sql.NullTime
	acquiredAt sql.NullTime
	now        time.Time
}

func (s rowState) live() bool {
	return s.exists && s.expiresAt.Valid && s.expiresAt.Time.After(s.now)
}

// classify turns a row state and the caller's fence into nil (lease is
// live and ours), ErrLockLost or ErrLeaseExpired, as a *LeaseError.
func classify(key string, fence uint64, s rowState) error {
	if s.exists && s.fence == fence && s.live() {
		return nil
	}
	e := &LeaseError{Key: key, Fence: fence}
	if s.exists {
		e.CurrentFence = s.fence
		if s.expiresAt.Valid {
			e.ExpiresAt = s.expiresAt.Time
		}
	}
	if !s.exists || s.fence != fence {
		e.Err = ErrLockLost
	} else {
		e.Err = ErrLeaseExpired
	}
	return e
}

// readState reads the lease row for key (no lock).
func readState(ctx context.Context, q queryer, table string, key string, cfg config) (rowState, error) {
	var (
		s     rowState
		fence sql.NullInt64
		owner sql.NullString
	)
	err := q.QueryRowContext(ctx, fmt.Sprintf(stateSQL, table, clockExpr("$2")), key, cfg.now()).
		Scan(&fence, &owner, &s.expiresAt, &s.acquiredAt, &s.now)
	if err != nil {
		return rowState{}, fmt.Errorf("pgleaselock: read lease %q: %w", key, err)
	}
	s.exists = fence.Valid
	s.fence = uint64(fence.Int64) //nolint:gosec // fence is CHECK (fence > 0)
	s.owner = owner.String
	return s, nil
}

// verifyIn checks fence against key's row inside tx and locks the row
// FOR SHARE until tx ends.
func verifyIn(ctx context.Context, tx *sql.Tx, table, key string, fence uint64, cfg config) error {
	var (
		s  rowState
		fv int64
	)
	err := tx.QueryRowContext(ctx, fmt.Sprintf(verifySQL, table, clockExpr("$2")), key, cfg.now()).
		Scan(&fv, &s.expiresAt, &s.now)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return classify(key, fence, rowState{})
	case err != nil:
		return fmt.Errorf("pgleaselock: verify lease %q: %w", key, err)
	}
	s.exists = true
	s.fence = uint64(fv) //nolint:gosec // fence is CHECK (fence > 0)
	return classify(key, fence, s)
}
