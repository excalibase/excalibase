#!/usr/bin/env bash
# A migration added or changed by this change must be backward compatible: the previous release
# runs on the new schema during an upgrade and after a rollback (EXC-906).
# Usage: BASE_REF=origin/main bash tests/migration-compat-test.sh
set -euo pipefail

dir=server-go/internal/storage/postgres/migrations
base=${BASE_REF:-origin/main}
here=$(cd "$(dirname "$0")/.." && pwd)

files=$(git diff --name-only --no-renames --diff-filter=AM "$base"...HEAD -- "$dir" | grep '\.up\.sql$' || true)
if [ -z "$files" ]; then
  echo "no migration added or changed against $base"
  exit 0
fi
# shellcheck disable=SC2086
python3 "$here/scripts/check-migration-compat.py" $files
echo "migrations are backward compatible"
