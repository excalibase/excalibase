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
  mkdir "$work/c$n"
  # What earlier migrations already created, so "new table" can mean new.
  printf 'CREATE TABLE users (id text);\nCREATE TABLE orgs (id int);\nCREATE TABLE credit_ledger (id int);\n' >"$work/c$n/000001_base.up.sql"
  file="$work/c$n/$(printf '%06d' "$2")_case.up.sql"
  printf '%s\n' "$3" >"$file"
  if run_check "$file"; then got=ok; else got=refuse; fi
  [ "$got" = "$1" ] || { echo "expected $1, got $got for: $3" >&2; exit 1; }
}
ok() { verdict ok 900 "$1"; }
floor='INSERT INTO schema_compat (min_binary_migration) VALUES (900) ON CONFLICT (id) DO UPDATE SET min_binary_migration = GREATEST(schema_compat.min_binary_migration, EXCLUDED.min_binary_migration);'
raise_floor="-- contract-step: the floor moves up with the drop
$floor"
refuse() { verdict refuse 900 "$1"; }

# Reviewer's bypass cases: each file is one case.
for want in ok refuse; do
  for f in "$here"/tests/migration-compat-cases/$want/*.sql; do
    verdict "$want" 900 "$(cat "$f")"
  done
done

# The reviewer's round 4 cases (version 130; users, orgs and credit_ledger exist already).
# Accepted ones are markers the checker takes at their word, listed in OPERATOR.md 7.1.
for want in ok refuse; do
  for f in "$here"/tests/migration-compat-cases/round4/$want/*.sql; do
    verdict "$want" 130 "$(cat "$f")"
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
ok "SET LOCAL lock_timeout = '10s';"
refuse "SET LOCAL search_path = x;"
ok 'CREATE EXTENSION IF NOT EXISTS pgcrypto;'
ok 'ALTER TABLE t ADD COLUMN c text;'
ok "ALTER TABLE t ADD COLUMN c text NOT NULL DEFAULT '';"
ok 'ALTER TABLE t ADD COLUMN c int NOT NULL DEFAULT 0, ADD COLUMN d boolean DEFAULT false;'
ok 'ALTER TABLE t ADD COLUMN c timestamptz NOT NULL DEFAULT now();'
ok 'ALTER TABLE t ADD COLUMN c timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP;'
ok "ALTER TABLE t ADD COLUMN c jsonb NOT NULL DEFAULT '{}'::jsonb;"
ok "ALTER TABLE t ADD COLUMN c text DEFAULT ''; ALTER TABLE t ALTER COLUMN c SET NOT NULL;"
ok "ALTER TABLE t ADD COLUMN \"c\" text DEFAULT ''; ALTER TABLE t ALTER COLUMN c SET NOT NULL;"
ok "ALTER TABLE t ADD COLUMN c text NOT NULL DEFAULT E'a\\nb';"
ok "ALTER TABLE t ADD COLUMN c text NOT NULL DEFAULT E'it\\'s';"
ok "/* DROP TABLE t; */ COMMENT ON TABLE t IS 'x';"
ok "/* a /* DROP TABLE t; */ DROP TABLE u; */ COMMENT ON TABLE t IS 'x';"
ok 'CREATE TABLE a$b$c (id int); COMMENT ON TABLE a$b$c IS $q$ DROP TABLE t; $q$;'

# A table is new only if no earlier migration created it, and a temp table never counts.
refuse 'CREATE TABLE IF NOT EXISTS users (id text); CREATE UNIQUE INDEX uq ON users (id);'
refuse 'CREATE TEMP TABLE tt (id int); CREATE UNIQUE INDEX uq ON tt (id);'
refuse 'CREATE TEMPORARY TABLE tt (id int); CREATE TRIGGER trg BEFORE INSERT ON tt FOR EACH ROW EXECUTE FUNCTION f();'
ok 'CREATE TABLE IF NOT EXISTS fresh (id text); CREATE UNIQUE INDEX uq ON fresh (id);'

# Any body, any quoting, is checked the same way: these words need a contract step.
for word in "ALTER TABLE orgs ADD COLUMN z int" "EXECUTE 'x'" "REVOKE ALL ON orgs FROM app_user" "DROP TABLE orgs" "TRUNCATE orgs" "ALTER TABLE orgs RENAME TO o" "GRANT ALL ON orgs TO app_user" "PERFORM format('%s', 1)" "PERFORM chr(68)"; do
  refuse "-- old-binary-safe: a block that only adds, says the author
DO \$\$ BEGIN $word; END \$\$;"
  refuse "-- old-binary-safe: a block that only adds, says the author
DO \$tag\$ BEGIN $word; END \$tag\$;"
  refuse "-- old-binary-safe: a block that only adds, says the author
DO 'BEGIN $(printf '%s' "$word" | sed "s/'/''/g"); END';"
  ok "-- contract-step: the block does it and the floor goes up
DO \$\$ BEGIN $word; END \$\$;
$raise_floor"
done
# Plain DML in a body is a backfill (DO) or runs only when called (function): old-binary-safe is enough.
for word in "DELETE FROM orgs" "UPDATE orgs SET id = 1" "INSERT INTO orgs VALUES (1)"; do
  ok "-- old-binary-safe: a backfill the old release never reads
DO \$\$ BEGIN $word; END \$\$;"
  ok "-- old-binary-safe: a trigger function that runs only when called
CREATE OR REPLACE FUNCTION f() RETURNS trigger LANGUAGE plpgsql AS \$tag\$ BEGIN $word; RETURN NEW; END \$tag\$;"
  ok "-- old-binary-safe: the same in a quoted body
DO 'BEGIN $word; END';"
done
ok '-- old-binary-safe: a block that only reads and raises
DO $$ BEGIN PERFORM 1; RAISE NOTICE '"'"'done'"'"'; END $$;'
refuse "-- old-binary-safe: comments do not hide the word
DO \$\$ BEGIN DROP/* x */TABLE orgs; END \$\$;"
ok "-- old-binary-safe: the words only sit in a comment
DO \$\$ BEGIN -- DELETE FROM orgs
PERFORM 1; /* DROP TABLE orgs */ END \$\$;"

# A DO block cannot create what needs a contract step at top level; domains and types are additions.
refuse "-- old-binary-safe: a block that only adds, says the author
DO \$\$ BEGIN CREATE RULE r AS ON INSERT TO orgs DO INSTEAD NOTHING; END \$\$;"
refuse "-- old-binary-safe: a block that only adds, says the author
DO \$\$ BEGIN CREATE POLICY p ON orgs USING (false); END \$\$;"
refuse "-- old-binary-safe: a block that only adds, says the author
DO \$\$ BEGIN CREATE UNIQUE INDEX uq ON orgs (id); END \$\$;"
ok "-- old-binary-safe: a block that only adds a domain
DO \$\$ BEGIN CREATE DOMAIN d AS text CHECK (VALUE <> ''); END \$\$;"
ok "-- old-binary-safe: a block that only adds a type
DO \$\$ BEGIN CREATE TYPE e AS ENUM ('a'); END \$\$;"
refuse "-- old-binary-safe: a block that creates a view
DO 'BEGIN CREATE VIEW v AS SELECT 1; END';"

# Quoting tricks inside bodies.
refuse "-- old-binary-safe: a doubled quote does not open a comment
DO 'BEGIN PERFORM ''-- ''; DROP TABLE orgs; END';"
refuse "-- old-binary-safe: a nested dollar-quoted string
DO \$\$ BEGIN PERFORM \$x\$ DROP TABLE orgs \$x\$; END \$\$;"
refuse "-- old-binary-safe: a SQL-standard body is read too
CREATE FUNCTION f() RETURNS int LANGUAGE sql BEGIN ATOMIC DROP TABLE orgs;
-- contract-step: the END of that body
END;
$raise_floor"

# Tables an earlier migration created or renamed are not new; a temp table does not count.
base_case() { # want base-sql case-sql
  n=$((n + 1))
  mkdir "$work/c$n"
  printf '%s\n' "$2" >"$work/c$n/000001_base.up.sql"
  printf '%s\n' "$3" >"$work/c$n/000900_case.up.sql"
  if run_check "$work/c$n/000900_case.up.sql"; then got=ok; else got=refuse; fi
  [ "$got" = "$1" ] || { echo "expected $1, got $got for: $3 (after $2)" >&2; exit 1; }
}
base_case refuse 'CREATE TABLE a (x int); ALTER TABLE a RENAME TO renamed;' 'CREATE TABLE IF NOT EXISTS renamed (x int); CREATE UNIQUE INDEX uq ON renamed (x);'
base_case ok 'CREATE TEMP TABLE tmpx (x int);' 'CREATE TABLE IF NOT EXISTS tmpx (x int); CREATE UNIQUE INDEX uq ON tmpx (x);'
base_case refuse 'CREATE TABLE a (x int);' 'CREATE TABLE IF NOT EXISTS a (x int); CREATE UNIQUE INDEX uq ON a (x);'

# DROP TRIGGER pairs with a CREATE TRIGGER of the same name on the same table, as statements.
ok '-- old-binary-safe: re-creates the trigger, same name and table
DROP TRIGGER IF EXISTS trg ON t;
-- old-binary-safe: the trigger only fills a new column
CREATE TRIGGER trg BEFORE DELETE ON t FOR EACH ROW EXECUTE FUNCTION f();'
refuse '-- old-binary-safe: another table
DROP TRIGGER IF EXISTS trg ON t;
-- old-binary-safe: the trigger only fills a new column
CREATE TRIGGER trg BEFORE DELETE ON u FOR EACH ROW EXECUTE FUNCTION f();'
refuse '-- old-binary-safe: another name
DROP TRIGGER IF EXISTS trg ON t;
-- old-binary-safe: the trigger only fills a new column
CREATE TRIGGER trg2 BEFORE DELETE ON t FOR EACH ROW EXECUTE FUNCTION f();'
refuse '-- old-binary-safe: no semicolon spacing hides a second statement
DROP TRIGGER IF EXISTS trg ON t;DROP TABLE orgs;
CREATE TRIGGER trg BEFORE DELETE ON t FOR EACH ROW EXECUTE FUNCTION f();'

# Everything else needs a marker.
refuse 'CREATE TABLE a$b$c (id int); DROP TABLE t; SELECT 1 $b$;'
refuse "ALTER TABLE t ADD COLUMN c bigint DEFAULT nextval('s');"
refuse 'ALTER TABLE t ADD COLUMN c uuid NOT NULL DEFAULT gen_random_uuid();'
refuse 'ALTER TABLE t ADD COLUMN c uuid DEFAULT gen_random_uuid();'
refuse 'ALTER TABLE t ADD COLUMN c serial;'
refuse 'ALTER TABLE t ADD COLUMN c bigserial;'
refuse 'ALTER TABLE t ADD COLUMN c smallserial NOT NULL;'
refuse 'ALTER TABLE t ADD COLUMN c text NOT NULL DEFAULT NULL::text;'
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
refuse 'ALTER TABLE t ADD COLUMN c text; ALTER TABLE t ALTER COLUMN c SET NOT NULL;'
refuse "ALTER TABLE t ADD COLUMN c text DEFAULT gen_random_uuid(); ALTER TABLE t ALTER COLUMN c SET NOT NULL;"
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

# Two markers, each on a comment-only line directly before ONE statement, with a real reason.
# old-binary-safe covers additions that need care (a backfill, a function, a trigger, a DO block);
# contract-step covers breaking changes and raises the compatibility floor.
floor='INSERT INTO schema_compat (min_binary_migration) VALUES (900) ON CONFLICT (id) DO UPDATE SET min_binary_migration = GREATEST(schema_compat.min_binary_migration, EXCLUDED.min_binary_migration);'
raise_floor="-- contract-step: the floor moves up with the drop
$floor"
marked='-- contract-step: nothing has read t since 1.8.0
DROP TABLE t;'
refuse "$marked"
ok "$marked
$raise_floor"
refuse "-- old-binary-safe: nothing has read t since 1.8.0
DROP TABLE t;
$raise_floor"
refuse "-- contract-step: short
DROP TABLE t;
$raise_floor"
refuse "-- contract-step: nothing has read t since 1.8.0

DROP TABLE t;
$raise_floor"
refuse "-- contract-step: nothing has read t since 1.8.0
DROP TABLE t;
DROP TABLE u;
$raise_floor"
refuse "-- contract-step: nothing has read t since 1.8.0
DROP TABLE t; DROP TABLE u;
$raise_floor"
refuse "DROP TABLE t; -- contract-step: nothing has read t since 1.8.0
DROP TABLE u;
$raise_floor"
refuse "-- contract-step:
DROP TABLE t;"
refuse "-- contract-step: covers the statement it sits above
DROP TABLE t
-- contract-step: sits inside the statement above, covers nothing
; DROP TABLE u;
$raise_floor"
refuse "CREATE TABLE a (id int); -- contract-step: a trailing comment is not a marker line
DROP TABLE u;
$raise_floor"
ok 'CREATE TABLE a (id int);

CREATE TABLE b (id int);'
refuse "$marked
$floor"
refuse "$marked
$raise_floor
-- contract-step: a second floor write that is out of range
INSERT INTO schema_compat (min_binary_migration) VALUES (901) ON CONFLICT (id) DO UPDATE SET min_binary_migration = GREATEST(schema_compat.min_binary_migration, EXCLUDED.min_binary_migration);"

# old-binary-safe: backfills, functions, triggers, DO blocks that only add; no floor raise.
ok '-- old-binary-safe: fills the new column, the old release never reads it
UPDATE t SET c = 1;'
ok '-- contract-step: also fine for an addition
UPDATE t SET c = 1;
'"$raise_floor"
refuse 'UPDATE t SET c = 1;'
ok '-- old-binary-safe: adds a helper function only
CREATE OR REPLACE FUNCTION f() RETURNS int AS $$ SELECT 2 $$ LANGUAGE sql;'
ok '-- old-binary-safe: adds a trigger that fills the new column
CREATE TRIGGER trg BEFORE INSERT ON t FOR EACH ROW EXECUTE FUNCTION f();'
ok '-- old-binary-safe: only adds a row to a lookup table
DO $$ BEGIN INSERT INTO t VALUES (1); END $$;'
refuse '-- old-binary-safe: a DO block that drops, which only a contract step may
DO $$ BEGIN ALTER TABLE t DROP COLUMN c; END $$;'
refuse "-- old-binary-safe: a DO block that drops, which only a contract step may
DO \$\$ BEGIN EXECUTE 'DROP TABLE t'; END \$\$;"
ok '-- old-binary-safe: a function that deletes rows only when called
CREATE OR REPLACE FUNCTION f() RETURNS void AS $$ BEGIN DELETE FROM t; END $$ LANGUAGE plpgsql;'
ok '-- old-binary-safe: the unique index guards a column nothing old writes
CREATE UNIQUE INDEX uq ON t (c);'
ok "-- old-binary-safe: a rewrite under a short lock, the table is small
ALTER TABLE t ADD COLUMN c uuid DEFAULT gen_random_uuid();"
refuse "-- old-binary-safe: a new NOT NULL column the old release cannot fill
ALTER TABLE t ADD COLUMN c text NOT NULL;"

# Dropping a trigger the same file creates again is an idempotent re-create, not a contract step.
ok '-- old-binary-safe: re-creates the trigger, same name
DROP TRIGGER IF EXISTS trg ON t;
-- old-binary-safe: the trigger only fills a new column
CREATE TRIGGER trg BEFORE DELETE ON t FOR EACH ROW EXECUTE FUNCTION f();'
refuse '-- old-binary-safe: drops a trigger nothing creates again
DROP TRIGGER IF EXISTS trg ON t;'
refuse "-- old-binary-safe: a DROP TRIGGER inside a body is a contract step
DO \$\$ BEGIN EXECUTE 'DROP TRIGGER IF EXISTS a ON t'; EXECUTE 'CREATE TRIGGER a BEFORE UPDATE OR DELETE ON t FOR EACH ROW EXECUTE FUNCTION f()'; END \$\$;"
refuse "-- old-binary-safe: truncates a table
DO \$\$ BEGIN EXECUTE 'CREATE TRIGGER a BEFORE TRUNCATE ON t FOR EACH STATEMENT EXECUTE FUNCTION f()'; TRUNCATE t; END \$\$;"

# Auto-safe on a table created in the same file: a unique index, a trigger, a new function.
ok 'CREATE TABLE u (id int); CREATE UNIQUE INDEX uq ON u (id);'
ok 'CREATE TABLE u (id int); CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS uq ON public.u (id);'
ok 'CREATE TABLE u (id int); CREATE TRIGGER trg BEFORE INSERT OR UPDATE ON u FOR EACH ROW EXECUTE FUNCTION f();'
ok 'CREATE FUNCTION f() RETURNS trigger AS $$ BEGIN RETURN NEW; END $$ LANGUAGE plpgsql;'
refuse 'CREATE TABLE u (id int); CREATE UNIQUE INDEX uq ON t (id);'
refuse 'CREATE UNIQUE INDEX uq ON u (id); CREATE TABLE u (id int);'
refuse 'CREATE TABLE u (id int); CREATE TRIGGER trg BEFORE INSERT ON t FOR EACH ROW EXECUTE FUNCTION f();'

# The floor is written in exactly one form.
sets="ON CONFLICT (id) DO UPDATE SET min_binary_migration = GREATEST(schema_compat.min_binary_migration, EXCLUDED.min_binary_migration)"
raise() { printf -- '-- contract-step: the floor moves up with the drop\n%s' "$1"; }
ok "$marked
$(raise "INSERT INTO schema_compat (min_binary_migration) VALUES (900) $sets;")"
ok "$marked
$(raise "INSERT INTO schema_compat (min_binary_migration) VALUES (130) $sets;")"
refuse "$marked
$(raise "INSERT INTO schema_compat (min_binary_migration) VALUES (901) $sets;")"
refuse "$marked
$(raise "INSERT INTO schema_compat (min_binary_migration) VALUES (0) $sets;")"
refuse "$marked
$(raise "INSERT INTO schema_compat (min_binary_migration) VALUES (900) ON CONFLICT (id) DO NOTHING;")"
refuse "$marked
$(raise "INSERT INTO schema_compat (min_binary_migration) VALUES (900) ON CONFLICT (id) DO UPDATE SET min_binary_migration = EXCLUDED.min_binary_migration;")"
refuse "$marked
$(raise "UPDATE schema_compat SET min_binary_migration = 900;")"
refuse "$marked
$(raise "DELETE FROM schema_compat;")"
refuse "$marked
$(raise "$floor")
-- contract-step: a second write that lowers it again
UPDATE schema_compat SET min_binary_migration = 1;"
refuse "-- old-binary-safe: sneaks the floor down inside a block
DO \$\$ BEGIN UPDATE schema_compat SET min_binary_migration = 0; END \$\$;"
ok 'CREATE TABLE IF NOT EXISTS schema_compat (id boolean PRIMARY KEY DEFAULT true CHECK (id), min_binary_migration integer NOT NULL DEFAULT 0);'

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
