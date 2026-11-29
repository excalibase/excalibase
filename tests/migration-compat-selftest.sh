#!/usr/bin/env bash
# Proves scripts/check-migration-compat.py refuses a migration the previous release cannot run
# against, and accepts the expanding kind and a marked contract step.
set -euo pipefail
here=$(cd "$(dirname "$0")/.." && pwd)
check="$here/scripts/check-migration-compat.py"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
n=0
verdict() { # want(ok|refuse) sql
  n=$((n + 1))
  printf '%s\n' "$2" >"$work/$n.up.sql"
  if python3 "$check" "$work/$n.up.sql" >/dev/null 2>&1; then got=ok; else got=refuse; fi
  [ "$got" = "$1" ] || { echo "expected $1, got $got for: $2" >&2; exit 1; }
}

verdict refuse 'ALTER TABLE t DROP COLUMN c;'
verdict refuse 'ALTER TABLE t DROP c;'
verdict refuse 'ALTER TABLE IF EXISTS t DROP COLUMN IF EXISTS c;'
verdict refuse 'DROP TABLE t;'
verdict refuse 'drop table if exists t;'
verdict refuse 'ALTER TABLE t RENAME COLUMN a TO b;'
verdict refuse 'ALTER TABLE t RENAME TO u;'
verdict refuse 'ALTER TABLE t ALTER COLUMN c SET NOT NULL;'
verdict refuse 'ALTER TABLE t ADD COLUMN c text NOT NULL;'
verdict refuse 'ALTER TABLE t ADD c int NOT NULL, ADD COLUMN d int;'
verdict refuse 'ALTER TABLE t ADD COLUMN d int, DROP COLUMN e;'

verdict ok 'ALTER TABLE t ADD COLUMN c text;'
verdict ok "ALTER TABLE t ADD COLUMN c text NOT NULL DEFAULT '';"
verdict ok 'ALTER TABLE t ADD COLUMN c bigint GENERATED ALWAYS AS IDENTITY NOT NULL;'
verdict ok 'CREATE TABLE u (id text NOT NULL, name text NOT NULL);'
verdict ok 'ALTER TABLE t ALTER COLUMN c DROP NOT NULL;'
verdict ok 'ALTER TABLE t ALTER COLUMN c DROP DEFAULT;'
verdict ok 'ALTER TABLE t DROP CONSTRAINT t_c_key;'
verdict ok 'ALTER TABLE t RENAME CONSTRAINT a TO b;'
verdict ok 'ALTER TABLE t ADD CONSTRAINT c_ck CHECK (c IS NOT NULL);'
verdict ok 'DROP INDEX idx_t_c;'
verdict ok 'CREATE INDEX idx_t_c ON t (c);'
verdict ok '-- drops nothing: DROP TABLE is only a word here
SELECT 1;'
verdict ok '/* DROP TABLE t; */ SELECT 1;'
verdict ok '-- contract-step: nothing reads t since 1.8.0
DROP TABLE t;'
verdict refuse '-- contract-step:
DROP TABLE t;'
echo "migration compat check behaves"
