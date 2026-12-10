# Design: the lease table's names are the ones ent gives it

Decided 2026-12-10, pgleaselock v0.1.7. Every table, index and constraint a ubgo package declares is named the way [entgo.io/ent](https://entgo.io) would name it, so an application that later describes its whole database with ent renames nothing. This page records ent's rules, where each comes from in ent's source, and what they give for `pgleaselock`'s one table.

## Result: nothing to rename

`pgleaselock` declares one table. Its names already are ent's, so v0.1.7 changes no name and no database:

| Object | Name (default table) | Why it is ent's |
|---|---|---|
| table | `ubgo_lock_leases` | snake_case of the plural of the type `UbgoLockLease` |
| primary key | `ubgo_lock_leases_pkey` | ent writes `PRIMARY KEY (...)` unnamed; Postgres names it `<table>_pkey` |
| fence check | `ubgo_lock_leases_fence_check` | ent writes an `entsql.Check` unnamed; Postgres names a check on one column `<table>_<column>_check` |
| NOT NULL (Postgres 18) | `ubgo_lock_leases_<column>_not_null` | ent writes `NOT NULL` inline; Postgres 18 names it `<table>_<column>_not_null` |

No index besides the key, no unique column, no foreign key. A table named with `WithTable` takes the same names on its own name (`custom_leases_pkey`, `Leases_fence_check`); only the default is ent's type name.

This was measured, not only read: ent v0.14.6's own migrate engine (`schema.NewMigrate(...).Create`, Atlas) creating the table for type `UbgoLockLease` (`gen.NewType(...).Table()`), with the six columns, the key on `name` and `entsql.Annotation{Check: "fence > 0"}`, on a fresh Postgres 17 and 18, gives a `pg_dump --schema-only` of the table identical to the one `pgleaselock.Migrate` makes, constraint names included. `TestEntNames` pins the names on every CI run.

## The type name

The type is the table's words in Go case, the package's prefix included: `ubgo_lock_` stays part of it, so the lease table sits with the other `ubgo_lock_` tables in an application's database. An ent schema for it would be:

```go
type UbgoLockLease struct{ ent.Schema }

func (UbgoLockLease) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").StorageKey("name").SchemaType(map[string]string{dialect.Postgres: "text"}),
		field.Int64("fence"),
		field.String("owner").Default("").SchemaType(map[string]string{dialect.Postgres: "text"}),
		field.Time("expires_at").Optional().Nillable(),
		field.Time("acquired_at"),
		field.Time("updated_at"),
	}
}

func (UbgoLockLease) Annotations() []schema.Annotation {
	return []schema.Annotation{entsql.Check("fence > 0")}
}
```

`SchemaType` keeps `text`: ent's default for a string on Postgres is `character varying`, which `pgleaselock` never used.

## ent's rules, from its source (v0.14.6)

- **Table**: `snake(rules.Pluralize(t.Name))`, unless the schema sets `entsql.Annotation{Table}` or `Config.Table`. `entc/gen/type.go` lines 302-310 (`Type.Table`); `snake` is `entc/gen/func.go` line 207 and the inflection rules (go-openapi/inflect's defaults plus ent's acronyms) `entc/gen/func.go` line 315.
- **Index**: the type name lower-cased with no underscores, then its columns, joined by `_` (`ubgolocklease_owner` for an index on `owner`), unless the index sets a storage key. `entc/gen/type.go` lines 689-694 (`addIndexes`).
- **Unique field**: `<table>_<column>_key` on Postgres and SQLite, the column's name on MySQL. `dialect/sql/schema/postgres.go` lines 158-171, `sqlite.go` line 149, `mysql.go` line 222 (`atUniqueC`).
- **Foreign key**: the symbol `fkSymbol` builds from the edge, owner and referenced table, `entc/gen/graph.go` lines 694 and 710.
- **Check**: unnamed for `entsql.Check`, named by its key for `entsql.Checks`, `dialect/sql/schema/atlas.go` line 1154 (`setAtChecks`).
- **Primary key and NOT NULL**: written unnamed and inline (`dialect/sql/schema/atlas.go`, the primary key at line 1059), so the engine names them.

## When the table changes

A new index on the lease table takes ent's name, `ubgolocklease_<columns>`; a unique column `ubgo_lock_leases_<column>_key`. A rename of an existing object goes through contrib/migrate's rename support (`migrate.RenameTable`, `RenameIndex`, `RenameConstraint`) with a raised `Generation`, as ubgo/auth v0.1.25 did, never a drop and create. The upgrade tests (`TestUpgrade_*`, fixture `pgleaselock/testdata/upgrade/`) then hold the renamed database to a fresh install's.
