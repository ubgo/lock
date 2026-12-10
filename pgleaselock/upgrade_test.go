package pgleaselock_test

import (
	"database/sql"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/ubgo/lock/pgleaselock"
	"github.com/ubgo/sqlb/contrib/migrate"
)

// The upgrade tests start from a database an earlier release made and
// require that this release leaves it exactly as a fresh install of this
// release would be: the same tables, columns, constraints and indexes under
// the same names, every lease row intact, and nothing new in the ledger.
// The names are the ones entgo.io/ent gives the type UbgoLockLease
// (docs/design/ent-naming.md), so a later move to ent renames nothing;
// TestEntNames pins them on a fresh install.

// upgradeFixture is testdata/upgrade/postgres.sql, a database
// pgleaselock v0.1.6 migrated and used (testdata/upgrade/gen.sh), loaded
// into the test's own schema and app schema.
func upgradeFixture(t *testing.T, db *sql.DB, schema, app string) {
	t.Helper()
	b, err := os.ReadFile("testdata/upgrade/postgres.sql")
	if err != nil {
		t.Fatal(err)
	}
	script := strings.NewReplacer("{{schema}}", schema, "{{app}}", app).Replace(string(b))
	if _, err := db.Exec(script); err != nil {
		t.Fatalf("loading the v0.1.6 fixture: %v", err)
	}
}

// upgradeTables are the lease tables the fixture holds, as WithTable names
// them, for the app schema app: the default name, a custom one and a
// schema-qualified upper-case one.
func upgradeTables(app string) []string {
	return []string{pgleaselock.DefaultTable, "custom_leases", app + ".Leases"}
}

// sqlTable is table (as WithTable names it) quoted for SQL text.
func sqlTable(table string) string {
	if s, n, ok := strings.Cut(table, "."); ok {
		return `"` + s + `"."` + n + `"`
	}
	return `"` + table + `"`
}

// withApp opens a test database with a schema app_<suffix> beside its own,
// dropped when the test ends, and returns the database, its own schema and
// the app schema.
func withApp(t *testing.T) (*sql.DB, string, string) {
	t.Helper()
	db := openDB(t)
	var schema string
	if err := db.QueryRow(`SELECT current_schema()`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	app := "app_" + schemaSuffix(t, db)
	if _, err := db.Exec(`CREATE SCHEMA ` + app); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = db.Exec(`DROP SCHEMA ` + app + ` CASCADE`) })
	return db, schema, app
}

// leaseRows is every row of table, one line per lease: its name, fence,
// owner, whether it is released, and its times as text, in name order.
func leaseRows(t *testing.T, db *sql.DB, table string) []string {
	t.Helper()
	rows, err := db.Query(`SELECT name, fence, owner, expires_at IS NULL,
		coalesce(expires_at::text, ''), acquired_at::text, updated_at::text
		FROM ` + sqlTable(table) + ` ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var (
			name, owner, exp, acq, upd string
			fence                      int64
			released                   bool
		)
		if err := rows.Scan(&name, &fence, &owner, &released, &exp, &acq, &upd); err != nil {
			t.Fatal(err)
		}
		out = append(out, fmt.Sprintf("%s fence=%d owner=%s released=%t %s|%s|%s", name, fence, owner, released, exp, acq, upd))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// schemaShape is everything the catalogue holds about the tables in schema
// and app, one line per column, constraint and index, with the two schema
// names written as {{schema}} and {{app}}, so two databases' shapes compare
// as text. It reads what pg_dump --schema-only writes: column types,
// nullability and defaults in order, every constraint (the NOT NULL ones
// Postgres 18 names too) by name and definition, and every index by name
// and definition.
func schemaShape(t *testing.T, db *sql.DB, schema, app string) []string {
	t.Helper()
	const q = `
SELECT 'column ' || n.nspname || '.' || c.relname || ' ' || a.attnum::text || ' ' || a.attname || ' ' ||
       format_type(a.atttypid, a.atttypmod) || ' notnull=' || a.attnotnull::text || ' default=' ||
       coalesce(pg_get_expr(d.adbin, d.adrelid), '')
  FROM pg_attribute a
  JOIN pg_class c ON c.oid = a.attrelid
  JOIN pg_namespace n ON n.oid = c.relnamespace
  LEFT JOIN pg_attrdef d ON d.adrelid = a.attrelid AND d.adnum = a.attnum
 WHERE n.nspname IN ($1, $2) AND c.relkind = 'r' AND a.attnum > 0 AND NOT a.attisdropped
UNION ALL
SELECT 'constraint ' || n.nspname || '.' || c.relname || ' ' || k.conname || ' ' || k.contype::text || ' ' ||
       pg_get_constraintdef(k.oid)
  FROM pg_constraint k
  JOIN pg_class c ON c.oid = k.conrelid
  JOIN pg_namespace n ON n.oid = c.relnamespace
 WHERE n.nspname IN ($1, $2)
UNION ALL
SELECT 'index ' || schemaname || '.' || tablename || ' ' || indexname || ' ' || indexdef
  FROM pg_indexes
 WHERE schemaname IN ($1, $2)`
	rows, err := db.Query(q, schema, app)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	names := strings.NewReplacer(app, "{{app}}", schema, "{{schema}}")
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, names.Replace(s))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	slices.Sort(out)
	return out
}

// freshShape is the shape of a fresh install of this release with the
// tables upgradeTables names.
func freshShape(t *testing.T) []string {
	t.Helper()
	db, schema, app := withApp(t)
	for _, table := range upgradeTables(app) {
		if err := pgleaselock.Migrate(ctx, db, pgleaselock.WithTable(table)); err != nil {
			t.Fatalf("fresh %s: %v", table, err)
		}
	}
	return schemaShape(t, db, schema, app)
}

// requireSameShape fails when got and want, two schemaShape results,
// differ, naming every line one has and the other lacks.
func requireSameShape(t *testing.T, got, want []string) {
	t.Helper()
	if slices.Equal(got, want) {
		return
	}
	for _, g := range got {
		if !slices.Contains(want, g) {
			t.Errorf("upgraded only: %s", g)
		}
	}
	for _, w := range want {
		if !slices.Contains(got, w) {
			t.Errorf("fresh only:    %s", w)
		}
	}
	t.FailNow()
}

// TestUpgrade_AReleasedDatabaseIsAFreshInstall loads a database v0.1.6
// migrated and used, under the default table, a custom name and a
// schema-qualified upper-case one, each with a released lease at fence 2
// and a live one, and runs this release's Migrate on each twice. Nothing is
// written to either ledger (the declaration is the one v0.1.6 recorded),
// every row is as it was, the catalogue is a fresh install's line for line,
// and the released lease's next take is fence 3: the fence never goes back
// across an upgrade.
func TestUpgrade_AReleasedDatabaseIsAFreshInstall(t *testing.T) {
	db, schema, app := withApp(t)
	upgradeFixture(t, db, schema, app)
	tables := upgradeTables(app)
	ledgers := []string{ledgerName(""), ledgerName(app)}
	rowsBefore := map[string][]string{}
	for _, table := range tables {
		rowsBefore[table] = leaseRows(t, db, table)
		if len(rowsBefore[table]) != 2 {
			t.Fatalf("%s: fixture rows %q, want released and held", table, rowsBefore[table])
		}
	}
	ledgerBefore := map[string]string{}
	for _, l := range ledgers {
		ledgerBefore[l] = kinds(ledgerRows(t, db, l))
	}
	for _, table := range tables {
		for range 2 {
			if err := pgleaselock.Migrate(ctx, db, pgleaselock.WithTable(table)); err != nil {
				t.Fatalf("%s: Migrate: %v", table, err)
			}
		}
	}
	for _, l := range ledgers {
		if got := kinds(ledgerRows(t, db, l)); got != ledgerBefore[l] {
			t.Errorf("ledger %s: Migrate wrote rows:\n got %s\nwant %s", l, got, ledgerBefore[l])
		}
	}
	for _, table := range tables {
		if got := leaseRows(t, db, table); !slices.Equal(got, rowsBefore[table]) {
			t.Errorf("%s: rows changed:\n got %q\nwant %q", table, got, rowsBefore[table])
		}
	}
	requireSameShape(t, schemaShape(t, db, schema, app), freshShape(t))
	for _, table := range tables {
		h, err := pgleaselock.NewFactory(db, pgleaselock.WithTable(table)).Acquire(ctx, "released")
		if err != nil {
			t.Fatalf("%s: acquire released: %v", table, err)
		}
		if h.Token() != 3 {
			t.Errorf("%s: fence after upgrade = %d, want 3", table, h.Token())
		}
		if err := h.Release(); err != nil {
			t.Fatal(err)
		}
	}
}

// TestUpgrade_ALegacyInstallIsAFreshInstall starts from tables a release up
// to v0.1.3 made with CREATE TABLE IF NOT EXISTS and no ledger, with a
// lease row each, and requires the same as the released upgrade: the rows
// intact and the catalogue a fresh install's line for line.
func TestUpgrade_ALegacyInstallIsAFreshInstall(t *testing.T) {
	db, schema, app := withApp(t)
	tables := upgradeTables(app)
	for _, table := range tables {
		installReleased(t, db, sqlTable(table))
		if _, err := db.Exec(`INSERT INTO ` + sqlTable(table) + ` (name, fence, owner, expires_at, acquired_at, updated_at)
			VALUES ('released', 7, 'worker-1', NULL, '2026-01-02 03:04:05+00', '2026-01-02 03:04:06+00')`); err != nil {
			t.Fatal(err)
		}
	}
	for _, table := range tables {
		before := leaseRows(t, db, table)
		if err := pgleaselock.Migrate(ctx, db, pgleaselock.WithTable(table)); err != nil {
			t.Fatalf("%s: Migrate: %v", table, err)
		}
		if got := leaseRows(t, db, table); !slices.Equal(got, before) {
			t.Errorf("%s: rows changed:\n got %q\nwant %q", table, got, before)
		}
	}
	requireSameShape(t, schemaShape(t, db, schema, app), freshShape(t))
}

// TestEntNames pins every name a fresh install gives the lease table to
// the one entgo.io/ent gives it (docs/design/ent-naming.md): the table is
// snake_case of the plural of its type, UbgoLockLease, so ubgo_lock_leases;
// ent writes its key and its CHECK unnamed and NOT NULL inline, so Postgres
// names them <table>_pkey, <table>_fence_check and, on Postgres 18,
// <table>_<column>_not_null. A table WithTable names gets the same names
// on its own name. Nothing else is created: no other index or constraint.
func TestEntNames(t *testing.T) {
	db, schema, app := withApp(t)
	var major int
	if err := db.QueryRow(`SELECT current_setting('server_version_num')::int / 10000`).Scan(&major); err != nil {
		t.Fatal(err)
	}
	for _, table := range upgradeTables(app) {
		if err := pgleaselock.Migrate(ctx, db, pgleaselock.WithTable(table)); err != nil {
			t.Fatalf("%s: %v", table, err)
		}
	}
	var want []string
	for _, c := range []struct{ ns, name string }{
		{"{{schema}}", "ubgo_lock_leases"},
		{"{{schema}}", "custom_leases"},
		{"{{app}}", "Leases"},
	} {
		prefix := c.ns + "." + c.name + " "
		want = append(want,
			"constraint "+prefix+c.name+"_pkey p",
			"constraint "+prefix+c.name+"_fence_check c",
			"index "+prefix+c.name+"_pkey",
		)
		if major >= 18 {
			for _, col := range []string{"name", "fence", "owner", "acquired_at", "updated_at"} {
				want = append(want, "constraint "+prefix+c.name+"_"+col+"_not_null n")
			}
		}
	}
	var got []string
	for _, line := range schemaShape(t, db, schema, app) {
		if strings.HasPrefix(line, "column ") || strings.Contains(line, migrate.DefaultLedgerTable) {
			continue
		}
		// Keep "constraint <table> <name> <type>" and "index <table> <name>".
		f := strings.Fields(line)
		if f[0] == "constraint" {
			got = append(got, strings.Join(f[:4], " "))
		} else {
			got = append(got, strings.Join(f[:3], " "))
		}
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("names:\n got %q\nwant %q", got, want)
	}
}
