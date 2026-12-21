#!/usr/bin/env bash
# Sets the release the single-host bundle defaults to (EXC-1093): every ${TAG:-x.y.z} in
# deploy/single-host/compose*.yaml and the number shown for TAG in docs/deployment/docker-local.md.
# Usage: bump-bundle-tag.sh <version> [root]    root defaults to the repository this script is in.
# Run it in the release pull request, before the tag: the bundle people clone is the tagged commit.
# check-release-bundle.sh is the other half: it fails when any of these lines names another version.
set -eu
version="${1:?version required, e.g. 1.10.0}"
root="${2:-$(cd "$(dirname "$0")/.." && pwd)}"
if ! printf '%s' "$version" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$'; then
  echo "version must be MAJOR.MINOR.PATCH with no v prefix, got '$version'" >&2
  exit 2
fi
docs="$root/docs/deployment/docker-local.md"
for file in "$root"/deploy/single-host/compose*.yaml; do
  sed -i -E "s/\\\$\{TAG:-[0-9A-Za-z.-]+\}/\${TAG:-$version}/g" "$file"
done
sed -i -E "/^\| \`TAG\` \|/s/\(\`[0-9A-Za-z.-]+\`\)/(\`$version\`)/" "$docs"
