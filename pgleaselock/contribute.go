package pgleaselock

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/ubgo/sqlb"
	"github.com/ubgo/sqlb/contrib/migrate"
	"github.com/ubgo/sqlb/pg"
)

// The lease table in contrib/migrate's auto mode. The table is declared
// once, in table_lease.go, as the CREATE TABLE a fresh database runs; an application
// that migrates its own modules with migrate.Auto passes Contribution in
// that one call, so the whole database is on one ledger, and Migrate is
// the same call for an application that uses this package alone. A table
// an earlier release made with CREATE TABLE IF NOT EXISTS has no ledger
// row; Auto finds it equal to the declaration and only records it.

// Owner is the lease table's owner in the auto-mode ledger. A table other
// than DefaultTable is a separate owner, "Owner@<table>", so two lease
// tables in one database never share ledger rows.
const Owner = "ubgo/lock/pgleaselock"

// Generation is the generation of the declared lease table: 1 for the
// shape every release up to v0.1.3 created. Raise it with every change to
// leaseTable; the generations test fails when the declaration changes
// under the same number.
const Generation = 1

// pgNameMax is the longest identifier Postgres keeps, in bytes
// (NAMEDATALEN - 1).
const pgNameMax = 63

// ownerName is the owner of the lease table configured in cfg.
func ownerName(cfg config) string {
	if cfg.table == DefaultTable {
		return Owner
	}
	return Owner + "@" + cfg.table
}

// splitTable splits a validated "table" or "schema.table" into its parts.
func splitTable(name string) sqlb.Table {
	if s, t, ok := strings.Cut(name, "."); ok {
		return sqlb.Table{Schema: s, Name: t}
	}
	return sqlb.Table{Name: name}
}

// constraintName is the name Postgres gives an unnamed column constraint
// (ChooseConstraintName in its source): table, column and label joined
// by underscores, the table and column cut one byte at a time, the longer
// first, until the name fits in 63 bytes. Names here are ASCII
// (quoteTable), so a byte is a character. The old CREATE TABLE wrote the
// fence CHECK unnamed, so the declaration must carry this name for an
// existing table to be adopted as it is.
func constraintName(table, column, label string) string {
	avail := pgNameMax - (len(label) + 1) - 1
	t, c := len(table), len(column)
	for t+c > avail {
		if t > c {
			t--
		} else {
			c--
		}
	}
	return table[:t] + "_" + column[:c] + "_" + label
}

// contribution is the lease table configured in cfg as a contribution.
func contribution(cfg config) (migrate.Contribution, error) {
	t, err := leaseTable(cfg)
	if err != nil {
		return migrate.Contribution{}, err
	}
	return migrate.Contribution{
		Owner:      ownerName(cfg),
		Generation: Generation,
		Engines:    []migrate.Engine{migrate.EnginePostgres},
		Tables:     []migrate.Table{t},
	}, nil
}

// Contribution is the lease table as a contrib/migrate contribution, for
// an application that runs one migrate.Auto for its whole database. Only
// [WithTable] matters among opts; its owner is [Owner], with
// "@<table>" appended for a table other than [DefaultTable]. Pass the
// same options the locks are built with. It fails on a table name
// WithTable would refuse.
func Contribution(opts ...Option) (migrate.Contribution, error) {
	return contribution(applyOptions(defaultConfig(), opts))
}

// migrateConfig is the configuration Migrate runs Auto with for the table
// cfg names: contrib/migrate's default ledger, sqlb_migrations, beside the
// lease table, in its schema when the name is schema-qualified (so the role
// needs CREATE on that schema only) and else where the search_path
// resolves it, under the ledger's default lock.
func migrateConfig(cfg config) migrate.Config {
	return migrate.Config{Dialect: pg.Dialect{}, Ledger: migrate.LedgerConfig{Schema: splitTable(cfg.table).Schema}}
}

// Migrate brings the lease table to this release's declaration with
// migrate.Auto over [Contribution]: on a fresh database it creates the
// table; on one an earlier release migrated it records the table as it is
// and runs nothing. The ledger is contrib/migrate's default table,
// sqlb_migrations, in the lease table's schema for a schema-qualified
// [WithTable] and else in the connection's search_path schema, under its
// default lock, so concurrent calls from many processes are safe and an
// application's own Auto on that ledger shares its rows. Only [WithTable]
// matters among opts. The schema of a schema-qualified table must already
// exist. A database a newer release migrated with a breaking change is
// refused (migrate.ErrNewerDatabase).
func Migrate(ctx context.Context, db *sql.DB, opts ...Option) error {
	cfg := applyOptions(defaultConfig(), opts)
	c, err := contribution(cfg)
	if err != nil {
		return err
	}
	if _, err := migrate.Auto(ctx, db, migrateConfig(cfg), c); err != nil {
		return fmt.Errorf("pgleaselock: migrate: %w", err)
	}
	return nil
}
