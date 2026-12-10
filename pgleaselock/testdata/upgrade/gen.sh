#!/usr/bin/env bash
# Regenerates postgres.sql, the upgrade fixture TestUpgrade_* loads: a
# database pgleaselock v0.1.6 (gen/go.mod) migrated and used, dumped with
# pg_dump and its schema names written as {{schema}} and {{app}}.
#
#   PGLEASELOCK_TEST_DSN='postgres://user:pass@localhost:5432/db?sslmode=disable' ./gen.sh
#
# PG_DUMP replaces the pg_dump command, for a server in a container:
#
#   PG_DUMP='docker exec pg17 pg_dump -U user db' ./gen.sh
#
# It creates and leaves the schemas lockfix and lockfix_app in that
# database; use a throwaway one. Dump with the oldest Postgres the module
# supports, so every newer server loads the file.
set -euo pipefail
cd "$(dirname "$0")"
(cd gen && GOWORK=off go run .)
${PG_DUMP:-pg_dump "$PGLEASELOCK_TEST_DSN"} --no-owner --no-privileges --inserts -n lockfix -n lockfix_app |
	grep -v -e '^--' -e '^SET ' -e '^SELECT pg_catalog.set_config' -e '^\\restrict' -e '^\\unrestrict' -e '^CREATE SCHEMA ' |
	cat -s |
	sed -e 's/lockfix_app/{{app}}/g' -e 's/lockfix/{{schema}}/g' > postgres.sql
echo "wrote $(pwd)/postgres.sql"
