#!/usr/bin/env bash
# Proves scripts/check-migration-compat.py accepts only the expanding shapes without a marker,
# demands a contract-step marker (and a raised compatibility floor) for everything else, and is
# not fooled by comments, strings, quoted names or dollar-quoted bodies. Also proves the diff gate
# (tests/migration-compat-test.sh) sees added, changed and renamed migrations.
set -euo pipefail
here=$(cd "$(dirname "$0")/.." && pwd)
check="$here/scripts/check-migration-compat.py"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
n=0

run_check() { # file -> exit status
  python3 "$check" "$1" >/dev/null 2>&1
}
verdict() { # want(ok|refuse) version sql
  n=$((n + 1))
  file="$work/$(printf '%06d' "$2")_case$n.up.sql"
  printf '%s\n' "$3" >"$file"
  if run_check "$file"; then got=ok; else got=refuse; fi
  [ "$got" = "$1" ] || { echo "expected $1, got $got for: $3" >&2; exit 1; }
}
ok() { verdict ok 900 "$1"; }
refuse() { verdict refuse 900 "$1"; }

# Reviewer's bypass cases: each file is one case.
for want in ok refuse; do
  for f in "$here"/tests/migration-compat-cases/$want/*.sql; do
    verdict "$want" 900 "$(cat "$f")"
  done
done

# Allowed without a marker.
ok 'CREATE TABLE u (id text NOT NULL, name text NOT NULL);'
ok 'CREATE TABLE IF NOT EXISTS u (id text PRIMARY KEY);'
ok 'CREATE INDEX idx_t_c ON t (c);'
ok 'CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_t_c ON t (c);'
ok 'COMMENT ON TABLE t IS $$what it is$$;'
ok 'CREATE SEQUENCE s;'
ok 'GRANT SELECT ON t TO app;'
ok 'CREATE EXTENSION IF NOT EXISTS pgcrypto;'
ok 'ALTER TABLE t ADD COLUMN c text;'
ok "ALTER TABLE t ADD COLUMN c text NOT NULL DEFAULT '';"
ok 'ALTER TABLE t ADD COLUMN c int NOT NULL DEFAULT 0, ADD COLUMN d boolean DEFAULT false;'
ok 'ALTER TABLE t ADD COLUMN c timestamptz NOT NULL DEFAULT now();'
ok "ALTER TABLE t ADD COLUMN c jsonb NOT NULL DEFAULT '{}'::jsonb;"
ok 'ALTER TABLE t ADD COLUMN c text; ALTER TABLE t ALTER COLUMN c SET NOT NULL;'
ok 'ALTER TABLE t ADD COLUMN "c" text; ALTER TABLE t ALTER COLUMN c SET NOT NULL;'
ok "ALTER TABLE t ADD COLUMN c text NOT NULL DEFAULT E'a\\nb';"
ok "ALTER TABLE t ADD COLUMN c text NOT NULL DEFAULT E'it\\'s';"
ok "/* DROP TABLE t; */ COMMENT ON TABLE t IS 'x';"
ok "/* a /* DROP TABLE t; */ DROP TABLE u; */ COMMENT ON TABLE t IS 'x';"
ok 'CREATE TABLE a$b$c (id int); COMMENT ON TABLE a$b$c IS $q$ DROP TABLE t; $q$;'

# Everything else needs a marker.
refuse 'CREATE TABLE a$b$c (id int); DROP TABLE t; SELECT 1 $b$;'
refuse "ALTER TABLE t ADD COLUMN c bigint DEFAULT nextval('s');"
refuse 'ALTER TABLE t ADD COLUMN c int DEFAULT (1 + 1);'
refuse 'ALTER TABLE t ADD UNIQUE (c);'
refuse 'ALTER TABLE t ADD PRIMARY KEY (c);'
refuse 'ALTER TABLE t ADD CHECK (c > 0);'
refuse 'ALTER TABLE t ADD FOREIGN KEY (c) REFERENCES u (id);'
refuse 'ALTER TABLE t DROP COLUMN c;'
refuse 'DROP TABLE t;'
refuse 'drop table if exists t;'
refuse 'ALTER TABLE t RENAME COLUMN a TO b;'
refuse 'ALTER TABLE t ALTER COLUMN c SET NOT NULL;'
refuse 'ALTER TABLE t ADD COLUMN c text NOT NULL;'
refuse 'ALTER TABLE t ADD COLUMN c bigint GENERATED ALWAYS AS IDENTITY NOT NULL;'
refuse 'ALTER TABLE t ADD COLUMN c int, ADD COLUMN d text NOT NULL;'
refuse 'ALTER TABLE t ALTER COLUMN c DROP NOT NULL;'
refuse 'ALTER TABLE t ALTER COLUMN c DROP DEFAULT;'
refuse 'ALTER TABLE t DROP CONSTRAINT t_c_key;'
refuse 'ALTER TABLE t RENAME CONSTRAINT a TO b;'
refuse 'ALTER TABLE t ADD CONSTRAINT c_ck CHECK (c IS NOT NULL);'
refuse 'DROP INDEX idx_t_c;'
refuse 'CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS u ON t (c);'
refuse 'UPDATE t SET c = 1;'
refuse 'SELECT 1;'
refuse 'ALTER TABLE s.t ADD COLUMN c text NOT NULL; ALTER TABLE t ALTER COLUMN c SET NOT NULL;'

# A marker goes on the line directly before the statement, with a real reason, and a
# contract step raises the compatibility floor to its own version.
floor='INSERT INTO schema_compat (min_binary_migration) VALUES (900) ON CONFLICT (id) DO UPDATE SET min_binary_migration = EXCLUDED.min_binary_migration;'
marked='-- contract-step: nothing has read t since 1.8.0
DROP TABLE t;'
refuse "$marked"
ok "$marked
-- contract-step: the floor moves up with the drop
$floor"
refuse "-- contract-step: short
DROP TABLE t;
-- contract-step: the floor moves up with the drop
$floor"
refuse "-- contract-step: nothing has read t since 1.8.0

DROP TABLE t;
-- contract-step: the floor moves up with the drop
$floor"
refuse "-- contract-step: nothing has read t since 1.8.0
DROP TABLE t;
DROP TABLE u;
-- contract-step: the floor moves up with the drop
$floor"
refuse "$marked
-- contract-step: the floor moves up with the drop
INSERT INTO schema_compat (min_binary_migration) VALUES (899);"
refuse "-- contract-step:
DROP TABLE t;"

# The diff gate: added, changed and renamed migrations are all checked.
dir=server-go/internal/storage/postgres/migrations
repo="$work/repo"
mkdir "$repo" && cd "$repo"
git init -q -b main . && git config user.email t@t && git config user.name t
mkdir -p "$dir" scripts tests
cp "$check" scripts/ && cp "$here/tests/migration-compat-test.sh" tests/
printf 'DROP TABLE legacy;\n' >"$dir/000001_old.up.sql"
printf 'CREATE TABLE a (id int);\n' >"$dir/000002_a.up.sql"
git add . && git commit -qm base
gate() { BASE_REF=main bash tests/migration-compat-test.sh >/dev/null 2>&1; }
git checkout -qb untouched && printf 'CREATE TABLE b (id int);\n' >"$dir/000003_b.up.sql" && git add . && git commit -qm ok
gate || { echo "a safe added migration was refused" >&2; exit 1; }
git checkout -qb added main && printf 'DROP TABLE a;\n' >"$dir/000003_c.up.sql" && git add . && git commit -qm bad
! gate || { echo "an added breaking migration was accepted" >&2; exit 1; }
git checkout -qb changed main && printf 'DROP TABLE a;\n' >"$dir/000002_a.up.sql" && git add . && git commit -qm bad
! gate || { echo "a changed breaking migration was accepted" >&2; exit 1; }
git checkout -qb renamed main && git mv "$dir/000002_a.up.sql" "$dir/000009_a.up.sql" && printf 'DROP TABLE a;\n' >"$dir/000009_a.up.sql" && git add . && git commit -qm bad
! gate || { echo "a renamed breaking migration was accepted" >&2; exit 1; }
echo "migration compat check behaves"
