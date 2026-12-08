#!/usr/bin/env sh
# EXC-677: app-registry-disk.sh for real, as root: the disk it makes is capped, noexec and this file's own
# filesystem; what it will not vouch for it refuses; --remove takes it out of the host's boot. It makes and
# removes a 1G file and a mount under a directory of its own; nothing else on the host is touched.
#
#   sudo sh deploy/single-host/tests/app-registry-disk-root.sh
set -eu

DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
SCRIPT="$DIR/../app-registry-disk.sh"
[ "$(id -u)" = 0 ] || { echo "run as root" >&2; exit 2; }
BASE=/srv/excalibase-registry-disk-test-$$
ROOT=$BASE/registry
SECOND=$BASE/second
PODMAN_ROOT=$BASE/podman
DROPINS=/etc/systemd/system/docker.service.d
fail() { echo "FAIL: $*" >&2; diagnose >&2; exit 1; }
# What the host shows of this test's mounts and loop devices, so a failure on a CI host says what was mounted.
diagnose() {
  echo "--- mounts under $BASE"; findmnt -rn -o TARGET,SOURCE,FSTYPE,OPTIONS | grep -F "$BASE" || true
  echo "--- loop devices of $BASE"; losetup -a | grep -F "$BASE" || true
  echo "--- last output"; cat "$BASE/out" 2>/dev/null || true
}
# A host that already orders Docker after a registry disk is a real install: this test stays off it.
for found in "$DROPINS"/excalibase-app-registry*.conf /etc/systemd/system/user@*.service.d/excalibase-app-registry*.conf; do
  [ ! -e "$found" ] || { echo "$found exists: this host has a registry disk of its own; run this test on another host" >&2; exit 2; }
done
cleanup() {
  for root in "$ROOT" "$SECOND" "$PODMAN_ROOT"; do
    sh "$SCRIPT" --remove --root "$root" >/dev/null 2>&1 || true
    umount "$root" 2>/dev/null || true
  done
  rm -rf "$BASE"
}
trap cleanup EXIT
dropin() { echo "$DROPINS/excalibase-app-registry-$(systemd-escape -p "$1").conf"; }
install -d -m 0755 -o 0 -g 0 "$BASE"
options() { findmnt -n --mountpoint "$ROOT" -o OPTIONS; }

# 1. A fresh disk: this file's filesystem, with every option, owned by the registry's user.
sh "$SCRIPT" --root "$ROOT" --size 1G >"$BASE/out" 2>&1 || fail "a first run: $(cat "$BASE/out")"
for needed in nosuid nodev noexec; do
  case ",$(options)," in *",$needed,"*) ;; *) fail "the disk is not mounted $needed: $(options)" ;; esac
done
[ "$(findmnt -n --mountpoint "$ROOT" -o FSTYPE)" = ext4 ] || fail "the disk is not ext4"
losetup -j "$ROOT.img" | cut -d: -f1 | grep -qxF "$(findmnt -n --mountpoint "$ROOT" -o SOURCE)" || fail "the mount is not $ROOT.img"
[ "$(stat -c %u:%g "$ROOT")" = 65533:65533 ] || fail "the disk belongs to $(stat -c %u:%g "$ROOT")"
[ -f "$ROOT/.excalibase-registry-disk" ] || fail "no marker on the disk"
grep -q 'owned by uid 65533' "$BASE/out" || fail "the run does not say who owns the disk: $(cat "$BASE/out")"
# What is copied there does not run.
cp /bin/sh "$ROOT/sh-copy" && chmod 0755 "$ROOT/sh-copy"
if "$ROOT/sh-copy" -c true 2>/dev/null; then fail "a binary on the disk ran"; fi
rm -f "$ROOT/sh-copy"
# The cap: a file larger than the disk does not fit, and the host's own disk is not what took the rest.
if dd if=/dev/zero of="$ROOT/filler" bs=1M count=1100 2>/dev/null; then fail "1100 MiB fitted on a 1G disk"; fi
rm -f "$ROOT/filler"

# 2. A second run changes nothing and does not format.
echo kept >"$ROOT/kept"
sh "$SCRIPT" --root "$ROOT" --size 1G >/dev/null 2>&1 || fail "a second run failed"
[ "$(cat "$ROOT/kept")" = kept ] || fail "a second run lost what the disk held"

# 3. --remove: unmounted, out of the boot, the file kept; the mount point is root's own, closed to the registry's user.
sh "$SCRIPT" --remove --root "$ROOT" >/dev/null 2>&1 || fail "--remove failed"
if findmnt -n --mountpoint "$ROOT" >/dev/null 2>&1; then fail "--remove left the disk mounted"; fi
[ -f "$ROOT.img" ] || fail "--remove deleted the disk's file"
! grep -qs "$ROOT" /etc/fstab || fail "--remove left the fstab line"
if [ -d /run/systemd/system ]; then
  [ ! -e "$(dropin "$ROOT")" ] || fail "--remove left Docker's drop-in"
  [ ! -e "/etc/systemd/system/$(systemd-escape -p --suffix=mount "$ROOT")" ] || fail "--remove left the mount unit"
fi
[ "$(stat -c %u:%a "$ROOT")" = 0:755 ] || fail "the bare mount point is $(stat -c %u:%a "$ROOT"), want root's 755"

# unmounted_for_good waits until nothing of the disk's is left to be torn down later: the unit's own state and
# the loop device it held, as systemd and udev notice a hand-made unmount late. A foreign disk mounted straight
# after must be there for the script to judge, not unmounted by a unit still working through the last one.
unmounted_for_good() {
  unit=$(systemd-escape -p --suffix=mount "$ROOT")
  for _ in $(seq 1 100); do
    if [ -d /run/systemd/system ] && systemctl is-active --quiet "$unit" 2>/dev/null; then sleep 0.2; continue; fi
    [ -z "$(losetup -j "$ROOT.img" 2>/dev/null)" ] || { sleep 0.2; continue; }
    break
  done
  if command -v udevadm >/dev/null 2>&1; then udevadm settle --timeout=10 2>/dev/null || true; fi
  if [ -d /run/systemd/system ] && systemctl is-active --quiet "$unit" 2>/dev/null; then fail "the mount unit is still active after the unmount"; fi
}

# 4. Mounted by hand without noexec: refused, never vouched for.
mount -o loop,nosuid,nodev "$ROOT.img" "$ROOT"
if sh "$SCRIPT" --root "$ROOT" >"$BASE/out" 2>&1; then fail "a disk mounted without noexec was accepted"; fi
grep -q 'noexec' "$BASE/out" || fail "the refusal does not name noexec: $(cat "$BASE/out")"
umount "$ROOT"
unmounted_for_good

# 5. Another filesystem on the mount point, with every option: refused, it is not this file.
truncate -s 64M "$BASE/other.img" && mkfs.ext4 -q -F "$BASE/other.img"
mount -o loop,nosuid,nodev,noexec "$BASE/other.img" "$ROOT"
foreign=$(findmnt -n --mountpoint "$ROOT" -o SOURCE)
if sh "$SCRIPT" --root "$ROOT" >"$BASE/out" 2>&1; then
  # Accepted: say whether the foreign disk was still there when the script judged it, or something took it away.
  [ "$(losetup -nO BACK-FILE "$foreign" 2>/dev/null)" = "$BASE/other.img" ] || fail "the foreign disk $foreign was unmounted before the script looked, by something else"
  fail "another filesystem on the mount point was accepted"
fi
grep -q "is not $ROOT.img" "$BASE/out" || fail "the refusal does not say whose mount it is: $(cat "$BASE/out")"
umount "$ROOT"

# 6. After a removal the same file mounts again with what it held.
sh "$SCRIPT" --root "$ROOT" >/dev/null 2>&1 || fail "a run after --remove failed"
[ "$(cat "$ROOT/kept")" = kept ] || fail "the disk was formatted again"
sh "$SCRIPT" --remove --root "$ROOT" >/dev/null 2>&1 || fail "the last --remove failed"

# 7. A second disk has an ordering of its own: making it and removing it leave the first one's alone.
if [ -d /run/systemd/system ]; then
  sh "$SCRIPT" --root "$ROOT" >/dev/null 2>&1 || fail "the first disk did not come back"
  first_unit=$(systemd-escape -p --suffix=mount "$ROOT")
  sh "$SCRIPT" --root "$SECOND" --size 1G >"$BASE/out" 2>&1 || fail "a second disk: $(cat "$BASE/out")"
  grep -qxF "After=$first_unit" "$(dropin "$ROOT")" 2>/dev/null || fail "a second disk took over the first one's ordering"
  grep -qxF "After=$(systemd-escape -p --suffix=mount "$SECOND")" "$(dropin "$SECOND")" 2>/dev/null || fail "the second disk has no ordering of its own"
  sh "$SCRIPT" --remove --root "$SECOND" >/dev/null 2>&1 || fail "removing the second disk failed"
  [ ! -e "$(dropin "$SECOND")" ] || fail "--remove left the second disk's drop-in"
  grep -qxF "After=$first_unit" "$(dropin "$ROOT")" 2>/dev/null || fail "removing the second disk removed the first one's ordering"
  sh "$SCRIPT" --remove --root "$ROOT" >/dev/null 2>&1 || fail "removing the first disk failed"
fi

# 8. Rootless Podman (--podman-user): the disk belongs to the host uid that user's containers run uid 65533 as,
# read from the user's ranges in order, and the mount is ordered before that user's services, not Docker.
install -d -m 0755 "$BASE/subid"
printf 'other:100000:65536\nnobody:300000:500\nnobody:400000:65536\n' >"$BASE/subid/subuid"
cp "$BASE/subid/subuid" "$BASE/subid/subgid"
SUBID_DIR=$BASE/subid sh "$SCRIPT" --root "$PODMAN_ROOT" --size 1G --podman-user nobody >"$BASE/out" 2>&1 || fail "a disk for rootless Podman: $(cat "$BASE/out")"
[ "$(stat -c %u:%g "$PODMAN_ROOT")" = 465032:465032 ] || fail "the Podman disk belongs to $(stat -c %u:%g "$PODMAN_ROOT"), want 465032, uid 65533 in nobody's containers"
grep -q 'owned by uid 465032' "$BASE/out" || fail "the run does not say who owns the Podman disk: $(cat "$BASE/out")"
# Every file on it is the registry's own: rootless Podman cannot label what belongs to the host's root (SELinux).
strangers=$(find "$PODMAN_ROOT" ! -user 465032 | head -3)
[ -z "$strangers" ] || fail "files on the Podman disk the registry's user does not own: $strangers"
if [ -d /run/systemd/system ]; then
  podman_unit=$(systemd-escape -p --suffix=mount "$PODMAN_ROOT")
  user_dropin="/etc/systemd/system/user@$(id -u nobody).service.d/excalibase-app-registry-$(systemd-escape -p "$PODMAN_ROOT").conf"
  grep -qxF "After=$podman_unit" "$user_dropin" 2>/dev/null || fail "the Podman disk is not ordered before nobody's services"
  grep -qxF "Before=user@$(id -u nobody).service" "/etc/systemd/system/$podman_unit" || fail "the mount unit is not before nobody's services"
  [ ! -e "$(dropin "$PODMAN_ROOT")" ] || fail "the Podman disk was ordered before Docker"
fi
# A host that moves to Docker and back: the disk waits for one engine at a time, and --remove leaves neither.
if [ -d /run/systemd/system ]; then
  sh "$SCRIPT" --root "$PODMAN_ROOT" >/dev/null 2>&1 || fail "the Podman disk was refused to Docker"
  [ -e "$(dropin "$PODMAN_ROOT")" ] && [ ! -e "$user_dropin" ] || fail "a disk moved to Docker still waits for the user's services"
  SUBID_DIR=$BASE/subid sh "$SCRIPT" --root "$PODMAN_ROOT" --podman-user nobody >/dev/null 2>&1 || fail "the disk did not move back to Podman"
  [ -e "$user_dropin" ] && [ ! -e "$(dropin "$PODMAN_ROOT")" ] || fail "a disk moved to Podman still waits for Docker"
fi
sh "$SCRIPT" --remove --root "$PODMAN_ROOT" >/dev/null 2>&1 || fail "removing the Podman disk failed"
if [ -d /run/systemd/system ]; then [ ! -e "$user_dropin" ] || fail "--remove left the user's drop-in"; fi

# 9. A parent others can write: refused before anything is made.
install -d -m 0775 -o 0 -g 1000 "$BASE/open"
if sh "$SCRIPT" --root "$BASE/open/registry" >"$BASE/out" 2>&1; then fail "a root under a group-writable directory was accepted"; fi
[ ! -e "$BASE/open/registry" ] && [ ! -e "$BASE/open/registry.img" ] || fail "a refused run left files"
install -d -m 0755 -o 1000 -g 0 "$BASE/theirs"
if sh "$SCRIPT" --root "$BASE/theirs/registry" >/dev/null 2>&1; then fail "a root under another user's directory was accepted"; fi
echo "app-registry-disk (root) ok"
