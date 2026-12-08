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
SUBID_DIR=$WORK/subid refused 'no id for uid 65533' --root /srv/registry --podman-user nobody
SUBID_DIR=$WORK/subid refused 'not both' --root /srv/registry --podman-user nobody --uid 65533
# A name that is an option is never passed on to id(1).
refused 'must not start with' --root /srv/registry --podman-user -n
# The id worked out is checked before anything is made: with stand-ins for id and getent, whose answers a test can set.
real_id=$(command -v id); real_getent=$(command -v getent)
mkdir "$WORK/shim"
cat >"$WORK/shim/id" <<SHIM
#!/bin/sh
if [ "\$1" = -u ] && [ "\$2" = -- ] && [ "\$3" = fakeuser ]; then echo "\${FAKE_ID:-70000}"; exit 0; fi
exec $real_id "\$@"
SHIM
cat >"$WORK/shim/getent" <<SHIM
#!/bin/sh
if [ "\$1" = passwd ]; then
  for taken in \${FAKE_GETENT_UIDS:-}; do [ "\$2" != "\$taken" ] || { echo "taken:x:\$taken:\$taken::/:/bin/false"; exit 0; }; done
  [ "\$2" = fakeuser ] && { echo "fakeuser:x:\${FAKE_ID:-70000}:\${FAKE_ID:-70000}::/:/bin/false"; exit 0; }
  exit 2
fi
exec $real_getent "\$@"
SHIM
chmod +x "$WORK/shim/id" "$WORK/shim/getent"; [ -z "${DEBUG_SHIM:-}" ] || { cat "$WORK/shim/getent"; cat "$WORK/subid/subuid"; }
mapped_from() { # <first host id of the range> : a fakeuser whose uid 65533 lands on <first> + 65532
  printf 'fakeuser:%s:70000\n' "$1" >"$WORK/subid/subuid"; cp "$WORK/subid/subuid" "$WORK/subid/subgid"
}
# shimmed <VAR=value>... -- <command>: in a subshell, with the stand-ins first on PATH.
# shellcheck disable=SC2163
shimmed() { ( export SUBID_DIR=$WORK/subid PATH="$WORK/shim:$PATH"; while [ "$1" != -- ]; do export "$1"; shift; done; shift; "$@" ); }
mapped_from 0
shimmed -- refused 'below 65536' --root /srv/registry --podman-user fakeuser
mapped_from 4468
shimmed FAKE_ID=70000 -- refused "the platform user's own" --root /srv/registry --podman-user fakeuser
mapped_from 4469
shimmed FAKE_GETENT_UIDS=70001 -- refused 'an account' --root /srv/registry --podman-user fakeuser
# Ids this big are printed whole, not as 4e+09.
mapped_from 3999934468
shimmed FAKE_GETENT_UIDS=4000000000 -- refused 'an account' --root /srv/registry --podman-user fakeuser
shimmed FAKE_ID=abc -- refused 'not a number' --root /srv/registry --podman-user fakeuser
if [ "$(id -u)" != 0 ]; then
  mapped_from 100000
  shimmed -- refused 'run as root' --root /srv/registry --size 1G --podman-user fakeuser
  never=/srv/excalibase-registry-test-$$
  refused 'run as root' --root "$never" --size 1G
  [ ! -e "$never" ] && [ ! -e "$never.img" ] || fail "a refused run left files behind"
fi
# What is mounted on the root is judged from the kernel's own list, with stand-ins for findmnt and losetup: one
# filesystem there, ext4, every option, on a loop device whose backing file is this disk's file (the kernel's own
# answer, not a match by inode). Anything else is refused and never vouched for.
sed -n '/^# verify_mount begin/,/^# verify_mount end/p' "$SCRIPT" >"$WORK/verify.sh"
[ -s "$WORK/verify.sh" ] || fail "app-registry-disk.sh has no verify_mount"
mkdir "$WORK/mnt"
cat >"$WORK/mnt/findmnt" <<'SHIM'
#!/bin/sh
cat "$FAKE_MOUNTS"
SHIM
cat >"$WORK/mnt/losetup" <<'SHIM'
#!/bin/sh
# losetup -nO BACK-FILE <device>
awk -v dev="$3" '$1 == dev { print $2 }' "$FAKE_LOOPS"
SHIM
chmod +x "$WORK/mnt/findmnt" "$WORK/mnt/losetup"
verified() { # <want: ok | the refusal's words> <mounts file text> <loops file text>
  want=$1
  printf '%s\n' "$2" >"$WORK/mounts"; printf '%s\n' "$3" >"$WORK/loops"
  if PATH="$WORK/mnt:$PATH" FAKE_MOUNTS=$WORK/mounts FAKE_LOOPS=$WORK/loops root=/srv/registry disk_file=/srv/registry.img \
      sh -c '. "$1"; verify_mount' sh "$WORK/verify.sh" >"$WORK/out" 2>&1; then got=ok; else got=$(cat "$WORK/out"); fi
  case $got in
    *"$want"*) ;;
    *) fail "verify_mount wanted '$want' for [$2] [$3]: $got" ;;
  esac
}
good='/srv/registry ext4 /dev/loop3 rw,nosuid,nodev,noexec,relatime'
verified ok "$good" '/dev/loop3 /srv/registry.img'
verified 'is not /srv/registry.img' "$good" '/dev/loop3 /srv/other.img'
verified 'is not /srv/registry.img' "$good" '/dev/loop4 /srv/registry.img'
verified 'not a loop device' '/srv/registry ext4 /dev/sda1 rw,nosuid,nodev,noexec' ''
verified 'more than one' "/srv/registry ext4 /dev/loop4 rw,nosuid,nodev,noexec
$good" '/dev/loop3 /srv/registry.img
/dev/loop4 /srv/other.img'
verified 'not the ext4' '/srv/registry xfs /dev/loop3 rw,nosuid,nodev,noexec' '/dev/loop3 /srv/registry.img'
verified 'not the ext4' '' ''
verified 'not mounted noexec' '/srv/registry ext4 /dev/loop3 rw,nosuid,nodev' '/dev/loop3 /srv/registry.img'
verified 'not mounted nosuid' '/srv/registry ext4 /dev/loop3 rw,nodev,noexec' '/dev/loop3 /srv/registry.img'
verified 'not mounted nodev' '/srv/registry ext4 /dev/loop3 rw,nosuid,noexec' '/dev/loop3 /srv/registry.img'
echo "app-registry-disk ok"
