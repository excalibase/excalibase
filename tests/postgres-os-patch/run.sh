#!/usr/bin/env bash
# Proves the OS patch layer (charts/excalibase-postgres/Dockerfile.os-patch) on a real image:
#   1. the Postgres server, every extension and every pgdg package is identical before and after;
#   2. the Debian-security packages named by the caller did move to a newer version;
#   3. the image still runs as the CNPG user (26), not root.
# Usage: run.sh IMAGE PACKAGE... (IMAGE is the published digest; PACKAGE are Debian packages that must be upgraded)
# Needs docker. Builds excalibase-os-patch-test:<pid> and removes it again.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd); root=$(cd "$here/../.." && pwd)
image=${1:?usage: run.sh IMAGE PACKAGE...}; shift
[ "$#" -gt 0 ] || { echo "name at least one package that must move" >&2; exit 2; }
tag="excalibase-os-patch-test:$$"; work=$(mktemp -d)
trap 'docker rmi -f "$tag" >/dev/null 2>&1 || true; rm -rf "$work"' EXIT

docker build -q -f "$root/charts/excalibase-postgres/Dockerfile.os-patch" --build-arg "IMAGE=$image" -t "$tag" "$root/charts/excalibase-postgres" >/dev/null
bash "$root/scripts/postgres-image-inventory.sh" "$image" > "$work/before.txt"
bash "$root/scripts/postgres-image-inventory.sh" "$tag" > "$work/after.txt"

fail=0
# 1. identical: the inventory has no Debian packages, so a diff here is a real change.
if ! diff -u "$work/before.txt" "$work/after.txt"; then echo "FAIL: server, extensions or pgdg packages changed" >&2; fail=1; fi
grep -q '^## extensions' "$work/before.txt" && [ "$(wc -l < "$work/before.txt")" -gt 40 ] || { echo "FAIL: inventory looks empty" >&2; fail=1; }

# 2. each named package moved to a newer version (control: the same packages did NOT move without the layer).
for pkg in "$@"; do
  old=$(docker run --rm --user 0 --entrypoint dpkg-query "$image" -W -f '${Version}' "$pkg")
  new=$(docker run --rm --user 0 --entrypoint dpkg-query "$tag" -W -f '${Version}' "$pkg")
  if dpkg --compare-versions "$new" gt "$old" 2>/dev/null || { [ "$new" != "$old" ] && ! command -v dpkg >/dev/null; }; then
    echo "ok: $pkg $old -> $new"
  else echo "FAIL: $pkg stayed at $old (now $new)" >&2; fail=1; fi
done

# 3. runtime user.
user=$(docker inspect -f '{{.Config.User}}' "$tag")
[ "$user" = "26" ] || { echo "FAIL: image user is '$user', CNPG needs 26" >&2; fail=1; }
[ "$fail" -eq 0 ] && echo "PASS: $image patched, inventory identical" || exit 1
