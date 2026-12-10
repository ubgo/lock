// Command gen makes the database the upgrade fixture is dumped from, with the
// pgleaselock release this module requires (v0.1.6, the last before the naming
// convention check): the lease table under its default name, under a custom name and
// schema-qualified, each migrated by that release's Migrate, with leases in
// every state. gen.sh runs it and dumps the result into postgres.sql.
package main

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/ubgo/lock/pgleaselock"
)

// The schemas the fixture is made in; gen.sh writes them as {{schema}} and
// {{app}} so the test can load the fixture into schemas of its own.
const (
	schema    = "lockfix"
	appSchema = "lockfix_app"
)

// longTTL keeps a fixture lease live whenever the test loads it.
const longTTL = 100 * 365 * 24 * time.Hour

func main() {
	dsn := os.Getenv("PGLEASELOCK_TEST_DSN")
	if dsn == "" {
		fail(fmt.Errorf("PGLEASELOCK_TEST_DSN is not set"))
	}
	ctx := context.Background()
	db, err := sql.Open("pgx", dsn)
	fail(err)
	// One connection, so the search_path set below holds for every statement.
	db.SetMaxOpenConns(1)
	for _, s := range []string{
		`DROP SCHEMA IF EXISTS ` + schema + ` CASCADE`,
		`DROP SCHEMA IF EXISTS ` + appSchema + ` CASCADE`,
		`CREATE SCHEMA ` + schema,
		`CREATE SCHEMA ` + appSchema,
		`SET search_path TO ` + schema,
	} {
		_, err := db.ExecContext(ctx, s)
		fail(err)
	}
	for _, table := range []string{pgleaselock.DefaultTable, "custom_leases", appSchema + ".Leases"} {
		opt := pgleaselock.WithTable(table)
		fail(pgleaselock.Migrate(ctx, db, opt))
		f := pgleaselock.NewFactory(db, opt, pgleaselock.WithTTL(longTTL), pgleaselock.WithOwner("worker-1"))
		// released: taken twice and released, so its row holds fence 2 and
		// no expiry.
		for range 2 {
			h, err := f.Acquire(ctx, "released")
			fail(err)
			fail(h.Release())
		}
		// held: taken once and still live.
		_, err := f.Acquire(ctx, "held")
		fail(err)
	}
}

func fail(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "gen:", err)
		os.Exit(1)
	}
}
