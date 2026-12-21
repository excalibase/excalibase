#!/usr/bin/env bash
# Waits until the Helm repository index lists the chart version of a release (EXC-1093). The chart is published by the
# service repository's chart-release workflow when the GitHub release is published; a release is not complete until
# the index names it.
# Usage: check-chart-published.sh <version>
# INDEX_URL   the index to read (default: the project's Helm repository; a file:// URL works for tests)
# TRIES, SLEEP_SECONDS   how often and how long apart to look (default 40 x 30 s, 20 minutes)
set -u
version="${1:?version required, e.g. 1.10.0}"
if ! printf '%s' "$version" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$'; then
  echo "version must be MAJOR.MINOR.PATCH with no v prefix, got '$version'" >&2
  exit 2
fi
url="${INDEX_URL:-https://excalibase.github.io/excalibase-service/index.yaml}"
tries="${TRIES:-40}"
pause="${SLEEP_SECONDS:-30}"
attempt=1
while :; do
  if curl -fsS --max-time 30 "$url" 2>/dev/null | sed 's/^[[:space:]-]*//' | grep -Fxq "version: $version"; then
    echo "chart $version is listed in the Helm index"
    exit 0
  fi
  [ "$attempt" -lt "$tries" ] || break
  attempt=$((attempt + 1))
  sleep "$pause"
done
echo "chart $version is not in the Helm index after $tries tries: publish the GitHub release in excalibase-service (chart-release.yml)" >&2
exit 1
