#!/usr/bin/env bash
# Fails unless the single-host bundle matches the release (EXC-1093). Three things must agree:
#   1. every ${TAG:-x.y.z} default in deploy/single-host/compose*.yaml is <version>;
#   2. the number docs/deployment/docker-local.md shows for TAG is <version>;
#   3. each first-party image exists in the registry at <version>: provisioning, studio, excalibase-auth,
#      excalibase-graphql, excalibase-watcher-go and deno-runtime (the six the chart names).
# Usage: check-release-bundle.sh <version>
# BUNDLE_ROOT   directory holding deploy/ and docs/ (default: this repository; the verify workflow points it at
#               the checkout of the release ref).
# INSPECT_DIGEST  stands in for scripts/inspect-digest.sh: exit 0 found, 3 missing, anything else a registry error.
set -u
version="${1:?version required, e.g. 1.10.0}"
here="$(cd "$(dirname "$0")" && pwd)"
root="${BUNDLE_ROOT:-$here/..}"
inspect="${INSPECT_DIGEST:-$here/inspect-digest.sh}"
if ! printf '%s' "$version" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$'; then
  echo "version must be MAJOR.MINOR.PATCH with no v prefix, got '$version'" >&2
  exit 2
fi
problems=0
note() { echo "FAIL: $*"; problems=$((problems + 1)); }

found=0
for file in "$root"/deploy/single-host/compose*.yaml; do
  while IFS=: read -r line rest; do
    found=$((found + 1))
    for tag in $(printf '%s' "$rest" | grep -Eo '\$\{TAG:-[0-9A-Za-z.-]+\}' | sed -E 's/.*:-//; s/\}//'); do
      [ "$tag" = "$version" ] || note "${file#"$root"/}:$line names $tag, the release is $version"
    done
  done < <(grep -nF '${TAG:-' "$file")
done
[ "$found" -gt 0 ] || note "no \${TAG:-x.y.z} default found under deploy/single-host: the check would pass on nothing"

docs="$root/docs/deployment/docker-local.md"
shown=$(grep -E '^\| `TAG` \|' "$docs" 2>/dev/null | grep -Eo '\(`[0-9A-Za-z.-]+`\)' | head -1 | tr -d '(`)')
[ "$shown" = "$version" ] || note "docs/deployment/docker-local.md shows TAG ${shown:-nothing}, the release is $version"

for image in provisioning studio excalibase-auth excalibase-graphql excalibase-watcher-go deno-runtime; do
  ref="docker.io/excalibase/$image:$version"
  status=0; "$inspect" "$ref" >/dev/null 2>&1 || status=$?
  case "$status" in
    0) ;;
    3) note "$ref does not exist in the registry" ;;
    *) note "$ref could not be checked (status $status)" ;;
  esac
done

if [ "$problems" -gt 0 ]; then
  echo "$problems problem(s): release $version is not complete" >&2
  exit 1
fi
echo "release $version: bundle defaults, docs and all six images agree"
