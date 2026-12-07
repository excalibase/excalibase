#!/usr/bin/env sh
# EXC-677 on rootless Podman, with the real engine: zot, run as compose.app-registry.yaml runs it, writes a
# registry disk made for --podman-user and is on the host neither root nor the platform's user; the
# platform's user and a container of uid 0 cannot write that disk. Without rootless Podman it is skipped,
# or fails with REQUIRE_PODMAN=1.
#
#   sh deploy/single-host/tests/app-registry-podman.sh [ROOT]
#
# ROOT is a disk made by `sudo ./app-registry-disk.sh --podman-user $(id -un) --root ROOT` (what CI gives).
# Without it a directory stands in for the mount: the same owner, no cap.
set -eu

DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
. "$DIR/../../ci/mirror-images.sh"
fail() { echo "FAIL: $*" >&2; exit 1; }
if ! command -v podman >/dev/null 2>&1 || [ "$(podman info --format '{{.Host.Security.Rootless}}' 2>/dev/null)" != true ]; then
  [ -z "${REQUIRE_PODMAN:-}" ] || fail "no rootless Podman here, and REQUIRE_PODMAN is set"
  echo "app-registry-podman skipped: no rootless Podman here"; exit 0
fi
COMPOSE_FILE=$DIR/../compose.app-registry.yaml
ZOT=$(sed -n 's/^    image: \(ghcr.io\/project-zot\/.*\)$/\1/p' "$COMPOSE_FILE")
RUN_AS=$(sed -n '/^  app-registry:$/,/^  provisioning:$/s/^    user: "\(.*\)"$/\1/p' "$COMPOSE_FILE")
[ -n "$ZOT" ] && [ "$RUN_AS" = 65533:65533 ] || fail "compose.app-registry.yaml: zot's image '$ZOT' or user '$RUN_AS' is not what this test knows"
ALPINE=$(mirror_ref docker.io/library/alpine:3.20@sha256:d9e853e87e55526f6b2917df91a2115c36dd7c696a35be12163d44e6e2a4b6bc)
NAME=excalibase-registry-podman-test-$$
WORK=$(mktemp -d)
ZOT_UID=${RUN_AS%%:*}
mapped=$(podman unshare awk -v id="$ZOT_UID" '$1 <= id && id < $1 + $3 {printf "%.0f", $2 + id - $1; exit}' /proc/self/uid_map)
[ -n "$mapped" ] || fail "this user's containers have no uid $ZOT_UID (no subordinate ids?)"

ROOT=${1:-}
made=
if [ -z "$ROOT" ]; then
  ROOT=$WORK/registry; made=1
  mkdir "$ROOT" && : >"$ROOT/.excalibase-registry-disk"
  podman unshare chown -R "$RUN_AS" "$ROOT"
fi
cleanup() {
  podman rm -f -t 0 "$NAME" >/dev/null 2>&1 || true
  # What the registry's user wrote is removed as that user.
  podman unshare rm -rf "$ROOT/store" "$ROOT/probe" ${made:+"$ROOT"} 2>/dev/null || true
  rm -rf "$WORK"
}
trap cleanup EXIT
hardened="--read-only --cap-drop ALL --security-opt no-new-privileges"

[ "$(stat -c %u "$ROOT")" = "$mapped" ] || fail "$ROOT belongs to uid $(stat -c %u "$ROOT"), want $mapped, uid $ZOT_UID of this user's containers"
[ "$mapped" != 0 ] && [ "$mapped" != "$(id -u)" ] || fail "uid $ZOT_UID of the containers is uid $mapped on the host: root or the platform's user"
if ( : >"$ROOT/probe" ) 2>/dev/null; then fail "the platform's user can write the registry's disk"; fi

# The disk check one-shot's view: the marker, read-only.
# shellcheck disable=SC2086
podman run --rm --network none $hardened -v "$ROOT:/registry-disk:ro,z" "$ALPINE" test -f /registry-disk/.excalibase-registry-disk \
  || fail "a container does not see the disk's marker"
# uid 0 in a container is the platform's user on the host: with no capabilities it cannot write the disk either.
# shellcheck disable=SC2086
if podman run --rm --network none --user 0:0 $hardened -v "$ROOT:/d:z" "$ALPINE" touch /d/probe 2>/dev/null; then
  fail "a container running as the platform's user wrote the registry's disk"
fi

# zot as the compose file runs it, with a key of this test's own.
openssl genrsa 2048 2>/dev/null | openssl rsa -pubout -out "$WORK/token.pub" 2>/dev/null || fail "openssl made no key"
chmod 0644 "$WORK/token.pub"
# shellcheck disable=SC2086
podman run -d --name "$NAME" --user "$RUN_AS" $hardened --tmpfs /tmp --memory 512m --pids-limit 256 \
  -v "$DIR/../app-registry/config.json:/etc/zot/config.json:ro,z" -v "$WORK/token.pub:/etc/zot/token/token.pub:ro,z" \
  -v "$ROOT:/var/lib/registry:z" "$ZOT" serve /etc/zot/config.json >/dev/null || fail "zot did not start"
code=
for _ in $(seq 30); do
  code=$(podman run --rm --network "container:$NAME" "$ALPINE" wget -q -S -O /dev/null http://127.0.0.1:5000/v2/ 2>&1 | awk '$1 ~ /^HTTP/ {print $2; exit}') || true
  [ "$code" = 401 ] && break
  [ "$(podman inspect "$NAME" --format '{{.State.Running}}' 2>/dev/null)" = true ] || break
  sleep 1
done
[ "$code" = 401 ] || fail "zot does not answer on the disk (got '$code'): $(podman logs "$NAME" 2>&1 | tail -5)"
owner=$(stat -c %u "$ROOT/store" 2>/dev/null || true)
[ "$owner" = "$mapped" ] || fail "zot's store belongs to uid '$owner' on the host, want $mapped"
echo "app-registry-podman ok (the registry is uid $mapped on the host)"
