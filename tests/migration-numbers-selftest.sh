#!/usr/bin/env bash
# Proves migration-numbers-test.sh refuses a duplicate and a number at or below main's highest.
set -euo pipefail
here=$(cd "$(dirname "$0")/.." && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
dir=server-go/internal/storage/postgres/migrations
cd "$work"
git init -q -b main . && git config user.email t@t && git config user.name t
mkdir -p "$dir" tests
cp "$here/tests/migration-numbers-test.sh" tests/
touch "$dir/000001_a.up.sql" "$dir/000002_b.up.sql"
git add . && git commit -qm base
run() { BASE_REF=${BASE:-main} bash tests/migration-numbers-test.sh >/dev/null 2>&1; }
git checkout -qb ok && touch "$dir/000003_c.up.sql" && git add . && git commit -qm ok
run || { echo "a number above main was refused" >&2; exit 1; }
git checkout -qb low main && touch "$dir/000001_x.up.sql" && git add . && git commit -qm low
! run || { echo "a duplicate number was accepted" >&2; exit 1; }
git checkout -qb below main && git mv "$dir/000002_b.up.sql" "$dir/000002_b2.up.sql" && touch "$dir/000000_z.up.sql" && git add . && git commit -qm below
! run || { echo "a number below main's highest was accepted" >&2; exit 1; }
# A merge that left two files on one number is repaired by renaming upward: renamed files are not additions below main's highest.
git checkout -qb broken main && touch "$dir/000002_c.up.sql" "$dir/000003_d.up.sql" && git add . && git commit -qm broken
git checkout -qb repaired broken && git mv "$dir/000003_d.up.sql" "$dir/000004_d.up.sql" && git mv "$dir/000002_c.up.sql" "$dir/000003_c.up.sql" && git commit -qm repaired
BASE=broken run || { echo "repairing a duplicate by renaming upward was refused" >&2; exit 1; }
# After a merge there is no base to compare with (BASE_REF=HEAD): a duplicate must still fail.
git checkout -qb pushed ok && touch "$dir/000003_dup.up.sql" && git add . && git commit -qm dup
! BASE_REF=HEAD bash tests/migration-numbers-test.sh >/dev/null 2>&1 || { echo "a duplicate on a pushed branch was accepted" >&2; exit 1; }
git checkout -q ok
BASE_REF=HEAD bash tests/migration-numbers-test.sh >/dev/null 2>&1 || { echo "a clean pushed branch was refused" >&2; exit 1; }
echo "migration number check behaves"
