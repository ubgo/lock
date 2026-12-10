package pgleaselock

import (
	"time"

	"github.com/ubgo/sqlb"
	"github.com/ubgo/sqlb/contrib/migrate"
	"github.com/ubgo/sqlb/ddl"
	"github.com/ubgo/sqlb/pg"
	"github.com/ubgo/sqlb/schema"
)

// leaseTable is the lease table, DefaultTable (ubgo_lock_leases) unless
// WithTable names another: one row is one lock key's lease, the fence it
// is on, who holds it and until when. Release keeps the row with
// expires_at NULL, so a key's fence never goes back. These are the
// columns and constraints every release has created; Generation counts
// changes to them.
func leaseTable(cfg config) (migrate.Table, error) {
	if _, err := quoteTable(cfg.table); err != nil {
		return nil, err
	}
	t := splitTable(cfg.table)
	// IfNotExists keeps the create harmless beside a process of an earlier
	// release creating the same table at the same moment.
	return pg.CreateTable(t).IfNotExists().Columns([]ddl.ColumnSpec{
		// The lock key.
		ddl.Column(sqlb.Col[string](t, "name")).As(ddl.Portable[string](schema.TypeText)).NotNull(),
		// Rises by one on every take and never goes back.
		ddl.Column(sqlb.Col[int64](t, "fence")).As(ddl.Portable[int64](schema.TypeBigInt)).NotNull(),
		// The holder's name (WithOwner), for a refused caller's error.
		ddl.Column(sqlb.Col[string](t, "owner")).As(ddl.Portable[string](schema.TypeText)).NotNull().Default(""),
		// When the lease ends; NULL once it is released.
		ddl.Column(sqlb.Col[*time.Time](t, "expires_at")).As(ddl.Portable[*time.Time](schema.TypeTimestamp)).Nullable(),
		// When the current fence was taken.
		ddl.Column(sqlb.Col[time.Time](t, "acquired_at")).As(ddl.Portable[time.Time](schema.TypeTimestamp)).NotNull(),
		// When the row last changed (take, extend or release).
		ddl.Column(sqlb.Col[time.Time](t, "updated_at")).As(ddl.Portable[time.Time](schema.TypeTimestamp)).NotNull(),
	}).Clause(
		// One row per key: every statement in sql.go finds the lease by its
		// name, and an Acquire of a new key inserts ON CONFLICT (name).
		pg.PrimaryKey(sqlb.Col[string](t, "name")),
		// A fence is never below 1: a new key is inserted with fence 1. The name is the one
		// Postgres gave the unnamed CHECK earlier releases wrote
		// (constraintName), so their tables are adopted as they are.
		pg.Check(
			ddl.TableConstraint{Table: t, Name: constraintName(t.Name, "fence", "check")},
			sqlb.Greater(sqlb.Col[int64](t, "fence"), 0),
		),
	), nil
}
