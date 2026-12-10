# Design: the lease table follows the naming convention

Decided 2026-12-10, pgleaselock v0.1.7. Every table, index and constraint a ubgo package declares follows one naming convention, so an application that keeps its own tables under the same convention finds the package's tables named the way it names its own. This page states the convention and what it gives for `pgleaselock`'s one table.

## The convention

- **Table**: snake_case of the plural of the table's type name, the package's prefix included (`UbgoLockLease` gives `ubgo_lock_leases`).
- **Index**: the type name lower-cased with no underscores, then its columns, joined by `_` (`ubgolocklease_owner` for an index on `owner`).
- **Unique column**: `<table>_<column>_key` on Postgres and SQLite, the column's own name on MySQL.
- **Primary key, check and NOT NULL**: written unnamed, so the engine names them: `<table>_pkey`, `<table>_<column>_check`, and on Postgres 18 `<table>_<column>_not_null`.

## Result: nothing to rename

`pgleaselock` declares one table. Its names already follow the convention, so v0.1.7 changes no name and no database:

| Object | Name (default table) | Why |
|---|---|---|
| table | `ubgo_lock_leases` | snake_case of the plural of the type `UbgoLockLease` |
| primary key | `ubgo_lock_leases_pkey` | the key is written unnamed; Postgres names it `<table>_pkey` |
| fence check | `ubgo_lock_leases_fence_check` | the check is written unnamed; Postgres names a check on one column `<table>_<column>_check` |
| NOT NULL (Postgres 18) | `ubgo_lock_leases_<column>_not_null` | written inline; Postgres 18 names it `<table>_<column>_not_null` |

No index besides the key, no unique column, no foreign key. A table named with `WithTable` takes the same names on its own name (`custom_leases_pkey`, `Leases_fence_check`); only the default follows the type name.

The type is the table's words in Go case, the package's prefix included: `ubgo_lock_` stays part of it, so the lease table sits with the other `ubgo_lock_` tables in an application's database. `TestNamingConvention` pins the names on a fresh install on every CI run (default, custom and schema-qualified tables).

## When the table changes

A new index on the lease table is named `ubgolocklease_<columns>`; a unique column `ubgo_lock_leases_<column>_key`. A rename of an existing object goes through contrib/migrate's rename support (`migrate.RenameTable`, `RenameIndex`, `RenameConstraint`) with a raised `Generation`, as ubgo/auth v0.1.25 did, never a drop and create. The upgrade tests (`TestUpgrade_*`, fixture `pgleaselock/testdata/upgrade/`) then hold the renamed database to a fresh install's.
