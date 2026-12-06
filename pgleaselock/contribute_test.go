package pgleaselock_test

import (
	"database/sql"
	"fmt"
	"strings"
	"testing"

	"github.com/ubgo/lock/pgleaselock"
	"github.com/ubgo/sqlb"
	"github.com/ubgo/sqlb/contrib/migrate"
	"github.com/ubgo/sqlb/contrib/migrate/migratetest"
	"github.com/ubgo/sqlb/ddl"
	"github.com/ubgo/sqlb/pg"
)

// releasedTableSQL is the lease table exactly as every release up to
// v0.1.3 created it, frozen: the database an existing install has. It is
// never edited; a test that needs another shape writes its own.
const releasedTableSQL = `CREATE TABLE IF NOT EXISTS %s (
	name        text        PRIMARY KEY,
	fence       bigint      NOT NULL CHECK (fence > 0),
	owner       text        NOT NULL DEFAULT '',
	expires_at  timestamptz,
	acquired_at timestamptz NOT NULL,
	updated_at  timestamptz NOT NULL
)`

// installReleased makes table (an SQL name, quoted as needed) the way
// the current release's Migrate did: no ledger, no row.
func installReleased(t *testing.T, db *sql.DB, table string) {
	t.Helper()
	if _, err := db.Exec(fmt.Sprintf(releasedTableSQL, table)); err != nil {
		t.Fatalf("released CREATE TABLE: %v", err)
	}
}

// ledgerRow is one row of the auto-mode ledger, as read back with SQL of
// the test's own.
type ledgerRow struct{ owner, name, kind string }

// ledgerRows reads every row of table, the ledger (a bare name, or one
// already quoted), in order.
func ledgerRows(t *testing.T, db *sql.DB, table string) []ledgerRow {
	t.Helper()
	if !strings.HasPrefix(table, `"`) {
		table = `"` + table + `"`
	}
	rows, err := db.Query(`SELECT owner, name, kind FROM ` + table + ` ORDER BY seq`)
	if err != nil {
		t.Fatalf("read ledger: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var out []ledgerRow
	for rows.Next() {
		var r ledgerRow
		if err := rows.Scan(&r.owner, &r.name, &r.kind); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// kinds is each row's owner and kind, "owner:kind", for comparing a
// ledger with what a run must have written.
func kinds(rs []ledgerRow) string {
	s := make([]string, len(rs))
	for i, r := range rs {
		s[i] = r.owner + ":" + r.kind
	}
	return strings.Join(s, " ")
}

// useLease takes and releases a lease on the table opts name, so a
// migrated table is shown to work with this release's statements.
func useLease(t *testing.T, db *sql.DB, opts ...pgleaselock.Option) {
	t.Helper()
	f := pgleaselock.NewFactory(db, opts...)
	h, err := f.Acquire(ctx, "job")
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	if err := h.Release(); err != nil {
		t.Fatalf("release: %v", err)
	}
}

// TestMigrate_TheReleasedTableIsAdopted runs Migrate on tables the
// current release made, with no ledger: the default name, a custom name,
// an upper-case one (quoted as written), a schema-qualified one and a
// 63-byte name (whose fence check Postgres named by cutting the table
// name). Each is recorded with no change, one state row under its owner,
// and a second Migrate writes nothing. The schema-qualified table's ledger
// is in its own schema, and nothing of it is in the search_path schema.
func TestMigrate_TheReleasedTableIsAdopted(t *testing.T) {
	db := openDB(t)
	app := "app_" + schemaSuffix(t, db)
	if _, err := db.Exec(`CREATE SCHEMA ` + app); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = db.Exec(`DROP SCHEMA ` + app + ` CASCADE`) })
	long := strings.Repeat("l", 63)
	cases := []struct {
		table, sqlName, owner, ledger string
	}{
		{pgleaselock.DefaultTable, `"ubgo_lock_leases"`, pgleaselock.Owner, ""},
		{"custom_leases", `"custom_leases"`, pgleaselock.Owner + "@custom_leases", ""},
		{"Leases", `"Leases"`, pgleaselock.Owner + "@Leases", ""},
		{app + ".leases", `"` + app + `"."leases"`, pgleaselock.Owner + "@" + app + ".leases", app},
		{long, `"` + long + `"`, pgleaselock.Owner + "@" + long, ""},
	}
	want := map[string][]string{}
	for _, c := range cases {
		installReleased(t, db, c.sqlName)
		opt := pgleaselock.WithTable(c.table)
		cb, err := pgleaselock.Contribution(opt)
		if err != nil {
			t.Fatal(err)
		}
		changes, err := migrate.PlanDB(ctx, db, migrate.Config{Dialect: pg.Dialect{}}, cb)
		if err != nil || len(changes) != 0 {
			t.Fatalf("%s: plan before Migrate: %v, %d changes:\n%s", c.table, err, len(changes), changes.Text())
		}
		if err := pgleaselock.Migrate(ctx, db, opt); err != nil {
			t.Fatalf("%s: Migrate: %v", c.table, err)
		}
		want[c.ledger] = append(want[c.ledger], c.owner+":state")
		ledger := ledgerName(c.ledger)
		if got := kinds(ledgerRows(t, db, ledger)); got != strings.Join(want[c.ledger], " ") {
			t.Fatalf("%s: ledger %s after adoption:\n got %s\nwant %s", c.table, ledger, got, strings.Join(want[c.ledger], " "))
		}
		if err := pgleaselock.Migrate(ctx, db, opt); err != nil {
			t.Fatalf("%s: second Migrate: %v", c.table, err)
		}
		if got := kinds(ledgerRows(t, db, ledger)); got != strings.Join(want[c.ledger], " ") {
			t.Fatalf("%s: a second Migrate wrote rows:\n got %s\nwant %s", c.table, got, strings.Join(want[c.ledger], " "))
		}
		useLease(t, db, opt)
	}
	// The search_path ledger holds only the unqualified tables' rows.
	if got := kinds(ledgerRows(t, db, ledgerName(""))); got != strings.Join(want[""], " ") {
		t.Fatalf("search_path ledger:\n got %s\nwant %s", got, strings.Join(want[""], " "))
	}
}

// ledgerName is the quoted ledger table in schema, or where the
// search_path resolves it when schema is empty.
func ledgerName(schema string) string {
	if schema == "" {
		return `"` + migrate.DefaultLedgerTable + `"`
	}
	return `"` + schema + `"."` + migrate.DefaultLedgerTable + `"`
}

// schemaSuffix is a name part unique to the test's database, for a
// schema the test creates beside its own.
func schemaSuffix(t *testing.T, db *sql.DB) string {
	t.Helper()
	var s string
	if err := db.QueryRow(`SELECT current_schema()`).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return strings.TrimPrefix(s, "sqlbtest_")
}

// TestMigrate_Fresh creates the table on an empty database, records the
// change and the state, and a second Migrate writes nothing. The table it
// makes is the one the released DDL makes: planning the released table's
// declaration against it finds nothing.
func TestMigrate_Fresh(t *testing.T) {
	db := openDB(t)
	f := pgleaselock.NewFactory(db, pgleaselock.WithTable("fresh_leases"))
	if err := f.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	owner := pgleaselock.Owner + "@fresh_leases"
	want := owner + ":change " + owner + ":state"
	if got := kinds(ledgerRows(t, db, migrate.DefaultLedgerTable)); got != want {
		t.Fatalf("ledger after a fresh Migrate:\n got %s\nwant %s", got, want)
	}
	if err := f.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if got := kinds(ledgerRows(t, db, migrate.DefaultLedgerTable)); got != want {
		t.Fatalf("a second Migrate wrote rows:\n got %s\nwant %s", got, want)
	}
	// The released DDL beside it makes the same table: the declaration
	// plans nothing for it either.
	installReleased(t, db, `"released_leases"`)
	cb, err := pgleaselock.Contribution(pgleaselock.WithTable("released_leases"))
	if err != nil {
		t.Fatal(err)
	}
	if changes, err := migrate.PlanDB(ctx, db, migrate.Config{Dialect: pg.Dialect{}}, cb); err != nil || len(changes) != 0 {
		t.Fatalf("plan for the released table: %v\n%s", err, changes.Text())
	}
	useLease(t, db, pgleaselock.WithTable("fresh_leases"))
}

// TestContribution_InTheApplicationsOneAuto is an application that runs
// one migrate.Auto for its whole database, with a ledger of its own: its
// own table and two lease tables (the default one an earlier release
// made, and a fresh one) are on that one ledger, and a second start
// applies nothing.
func TestContribution_InTheApplicationsOneAuto(t *testing.T) {
	db := openDB(t)
	installReleased(t, db, `"ubgo_lock_leases"`)

	jobs := sqlb.Table{Name: "jobs"}
	id := sqlb.Col[int64](jobs, "id")
	app := migrate.Contribution{Owner: "acme/jobs", Generation: 1, Tables: []migrate.Table{
		pg.CreateTable(jobs).Columns([]ddl.ColumnSpec{ddl.Column(id)}).Clause(pg.PrimaryKey(id)),
	}}
	leases, err := pgleaselock.Contribution()
	if err != nil {
		t.Fatal(err)
	}
	other, err := pgleaselock.NewFactory(db, pgleaselock.WithTable("batch_leases")).Contribution()
	if err != nil {
		t.Fatal(err)
	}
	cfg := migrate.Config{Dialect: pg.Dialect{}, Ledger: migrate.LedgerConfig{Table: "acme_migrations"}}
	res, err := migrate.Auto(ctx, db, cfg, app, leases, other)
	if err != nil {
		t.Fatal(err)
	}
	var created []string
	for _, c := range res.Applied {
		created = append(created, c.Owner+" "+c.Object)
	}
	wantCreated := `acme/jobs table "jobs"|` + pgleaselock.Owner + `@batch_leases table "batch_leases"`
	if got := strings.Join(created, "|"); got != wantCreated {
		t.Fatalf("applied:\n got %s\nwant %s", got, wantCreated)
	}
	want := "acme/jobs:change acme/jobs:state " + pgleaselock.Owner + ":state " +
		pgleaselock.Owner + "@batch_leases:change " + pgleaselock.Owner + "@batch_leases:state"
	if got := kinds(ledgerRows(t, db, "acme_migrations")); got != want {
		t.Fatalf("ledger:\n got %s\nwant %s", got, want)
	}
	res, err = migrate.Auto(ctx, db, cfg, app, leases, other)
	if err != nil || len(res.Applied) != 0 {
		t.Fatalf("second start: %v, applied %v", err, res.Applied)
	}
	if got := kinds(ledgerRows(t, db, "acme_migrations")); got != want {
		t.Fatalf("a second start wrote rows:\n got %s\nwant %s", got, want)
	}
	useLease(t, db)
	useLease(t, db, pgleaselock.WithTable("batch_leases"))
}

// TestContribution_RefusesABadTable is the table-name rule the locks
// apply, checked before a contribution is built.
func TestContribution_RefusesABadTable(t *testing.T) {
	for _, name := range []string{"bad name", "a.b.c", ""} {
		if _, err := pgleaselock.Contribution(pgleaselock.WithTable(name)); err == nil {
			t.Errorf("Contribution(WithTable(%q)) must fail", name)
		}
	}
}

// TestGenerations fails when the declared table changes under the same
// Generation (rewrite testdata/generations.txt with
// SQLB_UPDATE_GENERATIONS=1 after raising it).
func TestGenerations(t *testing.T) {
	c, err := pgleaselock.Contribution()
	if err != nil {
		t.Fatal(err)
	}
	migratetest.Generations(t, "testdata/generations.txt", pg.Dialect{}, c)
}

// TestMigrate_FreshUpperCaseAndNamedSchema creates "Leases" in the
// search_path schema and "Leases" in a named schema on an empty database:
// each table is quoted as written, its ledger rows land beside it (the
// named schema's ledger in that schema), a second Migrate writes nothing,
// and a lease works on each.
func TestMigrate_FreshUpperCaseAndNamedSchema(t *testing.T) {
	db := openDB(t)
	app := "app_" + schemaSuffix(t, db)
	if _, err := db.Exec(`CREATE SCHEMA ` + app); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = db.Exec(`DROP SCHEMA ` + app + ` CASCADE`) })
	for _, c := range []struct{ table, ledger string }{{"Leases", ""}, {app + ".Leases", app}} {
		opt := pgleaselock.WithTable(c.table)
		for range 2 {
			if err := pgleaselock.Migrate(ctx, db, opt); err != nil {
				t.Fatalf("%s: %v", c.table, err)
			}
		}
		owner := pgleaselock.Owner + "@" + c.table
		if got, want := kinds(ledgerRows(t, db, ledgerName(c.ledger))), owner+":change "+owner+":state"; got != want {
			t.Fatalf("%s: ledger:\n got %s\nwant %s", c.table, got, want)
		}
		useLease(t, db, opt)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM pg_class c JOIN pg_namespace s ON s.oid = c.relnamespace
		WHERE c.relname = 'Leases' AND s.nspname IN (current_schema(), $1)`, app).Scan(&n); err != nil || n != 2 {
		t.Fatalf("tables named Leases as written: %d, %v", n, err)
	}
}
