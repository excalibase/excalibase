#!/usr/bin/env sh
# EXC-880/881: CI takes third-party images from the mirror, with retries. EXC-1343: each Go integration
# part pulls its own images while its tests compile; the single-host boot shards still load one
# artifact that one job saved. A tagged image also keeps its original name, so a pull by code that
# names the original finds it local.
#
#   sh deploy/ci/third-party-images.sh list <set>          print the references of a set
#   sh deploy/ci/third-party-images.sh pull <set>...       pull the sets' images side by side, by the
#                                                          digest the tests pin, and time each
#   sh deploy/ci/third-party-images.sh save <set> <file>   pull each once, write <file> (tar.gz)
#   sh deploy/ci/third-party-images.sh load <set> <file>   load <file>; pull what is still missing
#   sh deploy/ci/third-party-images.sh check               fail when an integration test names an
#                                                          image the go-integration set lacks
#
# Sets: go-integration (testcontainers in the Go Integration shards), project-image (the one shard
# that also runs the extension tests) and, for the single-host boot shards, single-host-fence,
# single-host-smoke (every smoke shard), single-host-gvisor and single-host-mysql and
# single-host-documentdb (the extras only that shard needs). The first two also run apps.
# References carry the same digests the code pins; the lists are read from those sources.
set -eu

ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/../.." && pwd)
# EXC-881: with IMAGE_MIRROR set (CI) every Docker Hub image is pulled from ghcr.io/excalibase/mirror/.
# shellcheck disable=SC1091
. "$ROOT/deploy/ci/mirror-images.sh"
CATALOG="$ROOT/server-go/internal/config/postgres_catalog.yaml"
MYSQL_CATALOG="$ROOT/server-go/internal/config/mysql_catalog.yaml"
COMPOSE="$ROOT/deploy/single-host/compose.yaml"
TESTS="$ROOT/deploy/single-host/tests"
TESTIMAGES="$ROOT/server-go/internal/testutil/testimages/testimages.go"

# The CNPG operand a major's tests start (an anonymous ghcr pull before this script existed).
cnpg_base() {
  awk -v major="$1" '$1 == "-" && $2 == "major:" { current = $3; gsub(/"/, "", current) }
    $1 == "baseImage:" && current == major { print $2 }' "$CATALOG"
}

# Images the integration tests start. `check` fails when a test names one that is not here. Images a
# test builds in code ("postgres:" + major) are listed by hand: the majors 14 to 18 are all here.
list_go_integration() {
  cnpg_base 17
  cat <<'REFS'
busybox:1.36
docker.io/library/caddy:2.11
busybox:1.37.0@sha256:bdf57e528e45e4433820e045b29b4597825a1c9e38353532d90a01445013f82e
docker.io/pgvector/pgvector:1.0.0-pg16@sha256:e6d8e5e37ceb25639628e11ca011b90ff6f2b7beb9c2698b2575f3b0038a4c30
ghcr.io/cloudnative-pg/postgresql:16.4@sha256:99be063781d171d3971089b49c992706bdab9ccbd2b57cdf126c7542773aedfe
ghcr.io/project-zot/zot-minimal-linux-amd64:v2.1.22@sha256:27729292c45f1dc0a323b69292d15cc13a5ca4b8bf05f81106e7f89a2b1abd08
grafana/loki:3.7.8@sha256:1107dd5274e0ada47e42472b7a7e71f3b2a2fe878878108f3e2f9e51528f0193
haproxy:3.2.23-alpine
localstack/localstack:3.7
mysql:8.4
nats:2.10-alpine
natsio/nats-box:0.14.5@sha256:0784ab710aefaf6ef037ed797ee7dcde613c6ad208c4dbff1945fc7c1b5b5375
nginxinc/nginx-unprivileged:1.27
nginxinc/nginx-unprivileged:1.28
node:22-bookworm
pgvector/pgvector:pg16
postgres:14
postgres:14-alpine
postgres:15
postgres:15-alpine
postgres:16
postgres:16-alpine
postgres:17
postgres:17-alpine
postgres:18
rancher/k3s:v1.31.6-k3s1
REFS
}

# Images the integration tests name and no part pulls, because no test in CI starts them: the name, then
# why. `check` fails when one is no longer named, or is in the list above.
not_pulled() {
  cat <<'REFS'
ghcr.io/documentdb/documentdb/documentdb-local:latest only the DocumentDB protocol tests start it, and CI does not set EXCALIBASE_DOCUMENTDB_PROTOCOL_TESTS
nginx:1.27 a test writes the name into a database row and starts nothing
REFS
}

# The published project image of the catalogue's major 17, for the extension tests of one shard.
list_project_image() {
  awk '$1 == "-" && $2 == "major:" { current = $3; gsub(/"/, "", current) }
    $1 == "image:" && current == "17" { print $2 }' "$CATALOG"
}

# Reboot-order and bridge-fence checks: Docker in Docker and a python fake.
list_single_host_fence() {
  cat <<'REFS'
docker.io/library/alpine:3.20
docker.io/library/docker:27-dind
docker.io/library/docker:28-dind
docker.io/library/docker:29-dind
docker.io/library/python:3.12-alpine
REFS
}

# What every fresh install pulls: the compose file's own images and the tenant databases.
list_single_host_smoke() {
  PREPULL_LIST=1 sh "$TESTS/prepull-provisioning-images.sh" | grep '^postgres:'
  # Literal references in the compose file (the ${TAG} ones are the platform's own images,
  # built or pulled by the shard itself).
  sed -n 's/^ *image: \([^$ ]*\)$/\1/p' "$COMPOSE"
  # The registry of built images (EXC-677), which one smoke shard installs.
  sed -n 's/^ *image: \([^$ ]*\)$/\1/p' "$ROOT/deploy/single-host/compose.app-registry.yaml"
  sed -n 's/^x-watcher-image: &watcher_image \(.*\)$/\1/p' "$COMPOSE"
  sed -n 's/^x-document-watcher-image: &document_watcher_image \(.*\)$/\1/p' "$COMPOSE"
  echo docker.io/library/python:3.12-alpine
  # The realtime journey runs this one in every smoke run.
  PREPULL_LIST=1 sh "$TESTS/prepull-provisioning-images.sh" | grep '^busybox:'
}

# Apps, site builds and the DNS stand-in: the gvisor shard and the mysql shard (both run apps).
list_single_host_gvisor() {
  PREPULL_LIST=1 sh "$TESTS/prepull-provisioning-images.sh" | grep -v '^postgres:\|^busybox:'
  cat <<'REFS'
docker.io/coredns/coredns:1.11.3
docker.io/library/python:3.13-alpine
REFS
}

# Every catalog version: the journey provisions one that is not the newest.
list_single_host_mysql() {
  sed -n 's/^ *image: \([^$ ]*\)$/\1/p' "$MYSQL_CATALOG"
}

# DocumentDB journeys (EXC-929): the major's database image and the gateway beside it from the catalog, the
# Mongo client and the NATS client the journeys run. The documents watcher is in the smoke set (compose).
list_single_host_documentdb() {
  awk '$1 == "-" && $2 == "major:" { current = $3; gsub(/"/, "", current) }
    $1 == "image:" && current == "17" { print $2 }
    $1 == "documentDBGatewayImage:" { print $2 }' "$CATALOG"
  # shellcheck disable=SC2016 # the pattern is literal text of the journey file
  sed -n 's/^MONGO_IMAGE=$(mirror_ref \(.*\))$/\1/p' "$TESTS/documentdb-journey.sh"
  # shellcheck disable=SC2016 # the pattern is literal text of the journey file
  sed -n 's/^NATS_BOX=$(mirror_ref \(.*\))$/\1/p' "$TESTS/documentdb-realtime-journey.sh"
}

refs_of() {
  case "$1" in
    go-integration) list_go_integration ;;
    project-image) list_project_image ;;
    single-host-fence) list_single_host_fence ;;
    single-host-smoke) list_single_host_smoke ;;
    single-host-gvisor) list_single_host_gvisor ;;
    single-host-mysql) list_single_host_mysql ;;
    single-host-documentdb) list_single_host_documentdb ;;
    *) echo "unknown set: $1" >&2; exit 2 ;;
  esac | sed '/^$/d' | sort -u
}

# Three tries with a growing pause: a rate limit lifts, a network blip passes. No pause after the last.
pull_with_retry() {
  attempt=1
  while :; do
    docker pull -q "$1" >/dev/null && return 0
    echo "pull of $1 failed (try $attempt of 3)" >&2
    [ "$attempt" -lt 3 ] || return 1
    sleep $((attempt * 15))
    attempt=$((attempt + 1))
  done
}

# pinned <ref>: the reference with the digest testimages.go pins for it, as the tests will ask for it.
pinned() {
  case $1 in *@sha256:*) echo "$1"; return ;; esac
  name=$(hub_path "$1")
  digest=$(sed -n "s|.*\"${name:-$1}@\(sha256:[0-9a-f]*\)\".*|\1|p" "$TESTIMAGES" | head -n 1)
  echo "$1${digest:+@$digest}"
}

# One image of `pull`, timed from PULL_STARTED. A tagged entry also gets the mirror's tag and its own.
pull_one() {
  from=$(date +%s)
  source=$(mirror_ref "$(pinned "$1")")
  pull_with_retry "$source" || { echo "::error::could not pull $source; a test that needs it pulls it itself and fails"; return 1; }
  case $1 in
    *@sha256:*) ;;
    *)
      for tag in "$(mirror_ref "$1")" "$1"; do
        [ "$tag" = "$source" ] || docker tag "$source" "$tag"
      done
      ;;
  esac
  now=$(date +%s)
  echo "image there after $((now - PULL_STARTED)) s (pull $((now - from)) s): $1"
}

# A test that asks for an image on its way joins the download: the engine fetches a layer once.
pull_sets() {
  PULL_STARTED=$(date +%s)
  export PULL_STARTED
  refs=$(for set_name in "$@"; do refs_of "$set_name"; done)
  [ -n "$refs" ] || { echo "no images in: $*" >&2; exit 1; }
  if echo "$refs" | xargs -n 1 -P "${PULL_SIDE_BY_SIDE:-4}" sh "$ROOT/deploy/ci/third-party-images.sh" pull-one; then
    echo "all images there after $(($(date +%s) - PULL_STARTED)) s"
  else
    echo "::error::not every image was pulled, after $(($(date +%s) - PULL_STARTED)) s; see the error lines above"
    return 1
  fi
}

# Images the tests name through testimages, as name:tag: the constants integration files use.
testimage_names() {
  # shellcheck disable=SC2046,SC2013 # one word per file and per constant
  for constant in $(grep -ohE 'testimages\.[A-Za-z0-9]+' $(integration_files) | sed 's/.*\.//' | sort -u); do
    sed -n "s|^[[:space:]]*${constant}[[:space:]]*= \"\([^\"@]*\).*|\1|p" "$TESTIMAGES"
  done
}

# Go files that carry the integration build tag: tests, and the helpers they share.
integration_files() {
  grep -rlE '^//go:build .*integration' --include='*.go' "$ROOT/server-go"
}

# Image literals the integration tests carry: name:tag, not host:port or a scope like metrics:read,
# and not the made-up ghcr.io/acme/... references the tests only parse. A tag counts when it starts
# with a digit or is latest/main/pgNN, or when the name is an image the list already holds
# (nginx:alpine).
test_image_literals() {
  known_repos=$(refs_of go-integration | sed 's/[:@].*//' | sort -u)
  all=$(
    # shellcheck disable=SC2046 # one word per file
    grep -ohE '"[a-z0-9][a-z0-9._/-]*:[A-Za-z0-9][A-Za-z0-9._-]*(@sha256:[0-9a-f]{64})?"' $(integration_files) |
      tr -d '"' |
      grep -vE '^[^/]*\.[^/]*:[0-9]+$' |
      grep -vE '^ghcr\.io/(acme|a|x)/' |
      sort -u
  )
  echo "$all" | while read -r ref; do
    repo=${ref%%[:@]*}
    if echo "$ref" | grep -qE ':(v?[0-9][A-Za-z0-9._-]*|latest|main|pg[0-9]+)(@|$)' ||
       echo "$known_repos" | grep -qxF "$repo"; then
      echo "$ref"
    fi
  done
}

# Images built in code ("postgres:" + major, "postgres:%s"): the name must be one the list holds.
# "container:" + name is a network mode, not an image.
test_image_prefixes() {
  # shellcheck disable=SC2046 # one word per file
  grep -ohE '"[a-z][a-z0-9/._-]*:(%[sdv])?" *\+|"[a-z][a-z0-9/._-]*:%[sdv]' $(integration_files) |
    sed -E 's/^"//; s/:.*//' | grep -vxE 'localhost|sha256|container' | sort -u
}

check_go_integration() {
  known=$(refs_of go-integration)
  names=$(echo "$known" | sed 's/@sha256:.*//; s|^docker\.io/library/||; s|^docker\.io/||')
  excepted=$(not_pulled | sed 's/ .*//')
  named=$({ test_image_literals; testimage_names; } | sed 's/@sha256:.*//; s|^docker\.io/library/||; s|^docker\.io/||')
  stale=$(
    for ref in $excepted; do
      echo "$named" | grep -qxF "$ref" || echo "$ref: no integration test names it"
      ! echo "$names" | grep -qxF "$ref" || echo "$ref: it is in the list"
    done
  )
  [ -z "$stale" ] || {
    echo "deploy/ci/third-party-images.sh (not_pulled) holds exceptions that are no longer needed:" >&2
    echo "$stale" >&2
    exit 1
  }
  missing=$(
    test_image_literals | while read -r ref; do
      echo "$known" | grep -qxF "$ref" || echo "$excepted" | grep -qxF "${ref%%@sha256:*}" || echo "$ref"
    done
    testimage_names | while read -r ref; do
      echo "$names" | grep -qxF "$ref" || echo "$excepted" | grep -qxF "$ref" || echo "$ref"
    done
  )
  for repo in $(test_image_prefixes); do
    echo "$known" | grep -qE "^$repo[:@]" || missing="$missing
$repo:<built in code>"
  done
  [ -z "$(echo "$missing" | sed '/^$/d')" ] || {
    echo "integration tests name images that deploy/ci/third-party-images.sh (list_go_integration) lacks:" >&2
    echo "$missing" >&2
    exit 1
  }
  echo "every integration-test image is in the go-integration set"
}

cmd=${1:-}
set_name=${2:-}
case "$cmd" in
  list)
    refs_of "$set_name"
    ;;
  check)
    check_go_integration
    ;;
  pull)
    shift
    pull_sets "$@"
    ;;
  pull-one)
    pull_one "${2:?usage: pull-one <ref>}"
    ;;
  save)
    out=${3:?usage: save <set> <file>}
    refs=$(refs_of "$set_name")
    [ "$(echo "$refs" | grep -c .)" -ge 1 ] || { echo "too few references for $set_name:" >&2; echo "$refs" >&2; exit 1; }
    saved=
    for ref in $refs; do
      source=$(mirror_ref "$ref")
      pull_with_retry "$source" || { echo "could not pull $source" >&2; exit 1; }
      # A digest reference cannot be a tag; the code that pins one is pointed at the mirror instead.
      case $ref in *@sha256:*) ;; *) [ "$source" = "$ref" ] || docker tag "$source" "$ref" ;; esac
      saved="$saved $source"
      case $ref in *@sha256:*) ;; *) [ "$source" = "$ref" ] || saved="$saved $ref" ;; esac
    done
    # Not a pipe: dash has no pipefail, so a failed save must stop here, not become a green artifact.
    tar_file=${out%.gz}
    # shellcheck disable=SC2086 # one word per reference
    docker save -o "$tar_file" $saved
    gzip -1 -f "$tar_file"
    ls -l "$out"
    ;;
  load)
    file=${3:?usage: load <set> <file>}
    tar_file=${file%.gz}
    # GitHub has cut this download short without failing it; the pulls below then fetch every image.
    if gunzip -c "$file" > "$tar_file"; then
      docker load -i "$tar_file" >/dev/null
    else
      echo "::warning::$file is damaged; pulling the images instead"
    fi
    rm -f "$tar_file"
    # `docker save` and `load` drop a name@sha256 reference on every Docker storage driver, so those
    # always come back unnamed. Their layers are loaded, so this pull only fetches the manifest, from
    # the mirror. A tagged reference that is missing is a real miss: said out loud, then pulled as before.
    for ref in $(refs_of "$set_name"); do
      source=$(mirror_ref "$ref")
      case "$ref" in
        *@sha256:*) pull_with_retry "$source" || echo "::warning::could not pull $source; the test will try itself" ;;
        *)
          docker image inspect "$ref" >/dev/null 2>&1 && continue
          echo "::warning::$ref not found after load; pulling it"
          pull_with_retry "$source" || { echo "::warning::could not pull $source; the test will try itself"; continue; }
          [ "$source" = "$ref" ] || docker tag "$source" "$ref"
          ;;
      esac
    done
    ;;
  *)
    echo "usage: $0 list|save|load <set> [file] | pull <set>... | check" >&2
    exit 2
    ;;
esac
