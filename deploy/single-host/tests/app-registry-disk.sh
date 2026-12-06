#!/usr/bin/env sh
# EXC-677: app-registry-disk.sh refuses what would format or mount over something else, before it needs root.
# The mount itself is made and filled in the single-host boot (boot-smoke.sh, APP_REGISTRY=1).
#
#   sh deploy/single-host/tests/app-registry-disk.sh
set -eu

DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
SCRIPT="$DIR/../app-registry-disk.sh"
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT
fail() { echo "FAIL: $*" >&2; exit 1; }

refused() {
  want=$1; shift
  if sh "$SCRIPT" "$@" >/dev/null 2>"$WORK/err"; then fail "accepted: $*"; fi
  grep -q -- "$want" "$WORK/err" || fail "$*: refusal does not say '$want': $(cat "$WORK/err")"
}

refused 'absolute path' --root relative/dir
refused 'clean path' --root '/srv/a b'
refused 'clean path' --root /srv/../etc/registry
refused 'system directory' --root /etc/registry
refused 'system directory' --root /var/lib/docker/registry
refused 'system directory' --root /var/lib
for size in 0G 20 20T -5G 1.5G G ''; do
  refused '--size' --root /srv/registry --size "$size"
done
refused '--size' --root /srv/registry --size 100M
for uid in 0 abc -5 ''; do
  refused '--uid' --root /srv/registry --uid "$uid"
done
refused 'unknown option' --bogus
# Rootless Podman: the user must exist, not be root, and have ids for its containers; --uid is then worked out, not given.
mkdir "$WORK/subid" && printf 'someone:100000:65536\nnobody:300000:500\n' >"$WORK/subid/subuid"
refused 'no user' --root /srv/registry --podman-user excalibase-no-such-user
refused 'rootful Podman' --root /srv/registry --podman-user root
refused 'clean' --root /srv/registry --podman-user 'a b'
SUBID_DIR=$WORK/subid refused 'no id for uid 1000' --root /srv/registry --podman-user nobody
SUBID_DIR=$WORK/subid refused 'not both' --root /srv/registry --podman-user nobody --uid 1000
if [ "$(id -u)" != 0 ]; then
  never=/srv/excalibase-registry-test-$$
  refused 'run as root' --root "$never" --size 1G
  [ ! -e "$never" ] && [ ! -e "$never.img" ] || fail "a refused run left files behind"
fi
echo "app-registry-disk ok"
