#!/bin/sh
# Makes the disk the registry of built images keeps them on (EXC-677): a file of a fixed size holding an
# ext4 filesystem, mounted nosuid, nodev and noexec. The registry cannot grow past it, so builds cannot
# fill this host's disk. The file is sparse: it takes space only as images arrive. Docker cannot mount a
# file itself, so run this as root, once, before init.sh --app-registry; it is safe to run again and
# never formats a file that is already there.
#
#   sudo ./app-registry-disk.sh [--root /var/lib/excalibase-app-registry] [--size 20G] [--uid 65533]
#   sudo ./app-registry-disk.sh --podman-user USER [--root /var/lib/excalibase-app-registry] [--size 20G]
#   sudo ./app-registry-disk.sh --remove [--root /var/lib/excalibase-app-registry]
#
# --size is whole gigabytes, 1G or more, and is read only when the file is made. To grow it later: stop
# the registry, --remove, `truncate -s <new size> <root>.img`, `e2fsck -f <root>.img`, `resize2fs <root>.img`,
# then run this again.
# --uid owns the filesystem's root: the user the registry runs as (65533 in compose.app-registry.yaml, a uid
# no other service or image of the bundle uses).
# --podman-user: the platform's user on a rootless Podman host. The disk then belongs to the host id that
# user's containers run uid 65533 as (from /etc/subuid and /etc/subgid), so the registry is neither root nor
# the platform's user on the host, and the mount is ordered before that user's services instead of Docker.
# --remove unmounts the disk and takes back what this script put into the host's boot (the mount unit and
# Docker's ordering after it, or the fstab line). <root>.img and the images in it stay; delete the file to
# free the space. Docker only waits for the mount, never requires it: a disk that does not mount leaves
# Docker starting and the registry alone down, and --remove is the way out if you want it gone.
set -eu

root=/var/lib/excalibase-app-registry
size=20G
registry_uid=65533
uid=$registry_uid
uid_given=
podman_user=
remove=
marker=.excalibase-registry-disk
options=loop,nosuid,nodev,noexec
while [ $# -gt 0 ]; do
  case $1 in
    --root) root=${2-}; shift 2 ;;
    --size) size=${2-}; shift 2 ;;
    --uid) uid=${2-}; uid_given=1; shift 2 ;;
    --podman-user) podman_user=${2-}; [ -n "$podman_user" ] || podman_user=' '; shift 2 ;;
    --remove) remove=1; shift ;;
    *) echo "app-registry-disk.sh: unknown option $1" >&2; exit 2 ;;
  esac
done
case $root in
  /?*) ;;
  *) echo "app-registry-disk.sh: --root must be an absolute path below /" >&2; exit 2 ;;
esac
case $root in
  *[!A-Za-z0-9/._-]* | */ | *//* | */./* | */../* | */. | */..) echo "app-registry-disk.sh: --root must be a clean path of letters, digits and / . _ -" >&2; exit 2 ;;
esac
# A system directory is never the root: a filesystem would be mounted over it.
case $root in
  /etc | /etc/* | /usr | /usr/* | /bin | /bin/* | /sbin | /sbin/* | /lib | /lib/* | /lib64 | /lib64/* | /boot | /boot/* | /dev | /dev/* | /proc | /proc/* | /sys | /sys/* | /run | /run/* | /home | /home/* | /root | /root/* | /tmp | /tmp/* | /var | /var/lib | /var/lib/docker | /var/lib/docker/* | /var/lib/containerd | /var/lib/containerd/*)
    echo "app-registry-disk.sh: $root is a system directory; use a directory of its own such as /var/lib/excalibase-app-registry" >&2; exit 2 ;;
esac
case $size in
  [1-9]G | [1-9][0-9]G | [1-9][0-9][0-9]G | [1-9][0-9][0-9][0-9]G) ;;
  *) echo "app-registry-disk.sh: --size must be whole gigabytes from 1G to 9999G, such as 20G" >&2; exit 2 ;;
esac
case $uid in
  '' | *[!0-9]* | 0 | ?????????*) echo "app-registry-disk.sh: --uid must be a number from 1 to 99999999" >&2; exit 2 ;;
esac
gid=$uid
waits=docker.service
# mapped_id <file>: the host id uid $registry_uid has in the user's containers: container ids from 1 on take the user's ranges in
# order. printf %.0f, or awk prints a big id as 4e+09 (and mawk clamps %d at 2^31).
mapped_id() {
  awk -F: -v user="$podman_user" -v id="$user_id" -v want="$registry_uid" 'BEGIN { next_id = 1 }
    $1 == user || $1 == id { if (want < next_id + $3) { printf "%.0f", $2 + want - next_id; exit } next_id += $3 }' "$1" 2>/dev/null || true
}
# usable_id <id> <what>: a host id that is a number, outside every account's range, not root's and not the platform user's.
usable_id() {
  case $1 in
    '' | *[!0-9]*) echo "app-registry-disk.sh: the host id for $2 is '$1', not a number" >&2; exit 2 ;;
  esac
  if [ "$1" -lt 65536 ]; then
    echo "app-registry-disk.sh: the host id for $2 is $1, below 65536, where accounts live; $podman_user's range in /etc/subuid and /etc/subgid is not one for containers" >&2; exit 2
  fi
  if [ "$1" = "$user_id" ]; then
    echo "app-registry-disk.sh: the host id for $2 is $1, the platform user's own; the registry must not be that user" >&2; exit 2
  fi
  if getent passwd "$1" >/dev/null 2>&1; then
    echo "app-registry-disk.sh: the host id for $2 is $1, an account on this host (getent passwd); the registry must be no one's" >&2; exit 2
  fi
}
if [ -n "$podman_user" ]; then
  [ -z "$uid_given" ] || { echo "app-registry-disk.sh: --podman-user works out the disk's owner; give it or --uid, not both" >&2; exit 2; }
  case $podman_user in
    -*) echo "app-registry-disk.sh: --podman-user must not start with -" >&2; exit 2 ;;
    *[!A-Za-z0-9._-]*) echo "app-registry-disk.sh: --podman-user must be a clean user name" >&2; exit 2 ;;
  esac
  user_id=$(id -u -- "$podman_user" 2>/dev/null) || { echo "app-registry-disk.sh: no user $podman_user on this host" >&2; exit 2; }
  case $user_id in
    '' | *[!0-9]*) echo "app-registry-disk.sh: the id of $podman_user is '$user_id', not a number" >&2; exit 2 ;;
  esac
  [ "$user_id" != 0 ] || { echo "app-registry-disk.sh: the platform user is not root: rootful Podman is not supported" >&2; exit 2; }
  uid=$(mapped_id "${SUBID_DIR:-/etc}/subuid")
  gid=$(mapped_id "${SUBID_DIR:-/etc}/subgid")
  if [ -z "$uid" ] || [ -z "$gid" ]; then
    echo "app-registry-disk.sh: $podman_user has no id for uid $registry_uid of its containers in ${SUBID_DIR:-/etc}/subuid and subgid; rootless Podman needs those ranges (see init.sh --grow-subids)" >&2; exit 2
  fi
  usable_id "$uid" "uid $registry_uid"
  usable_id "$gid" "gid $registry_uid"
  waits=user@$user_id.service
fi
[ "$(id -u)" = 0 ] || { echo "app-registry-disk.sh: run as root" >&2; exit 1; }

disk_file=$root.img
# One drop-in per disk, named after its mount unit: a second --root, or its --remove, leaves the first one's ordering alone.
dropin_for() { echo "/etc/systemd/system/$waits.d/excalibase-app-registry-${1%.mount}.conf"; }
# Whichever engine the disk was last ordered before.
remove_dropins() {
  for waiting in /etc/systemd/system/docker.service.d /etc/systemd/system/user@*.service.d; do
    rm -f "$waiting/excalibase-app-registry-${1%.mount}.conf"
  done
}
mounted() { findmnt -n --mountpoint "$root" -o SOURCE >/dev/null 2>&1; }
with_systemd() { command -v systemctl >/dev/null 2>&1 && [ -d /run/systemd/system ]; }
fstab_without() { awk -v file="$disk_file" -v dir="$root" '!($1 == file && $2 == dir)' /etc/fstab; }

if [ -n "$remove" ]; then
  if with_systemd; then
    unit=$(systemd-escape -p --suffix=mount "$root")
    systemctl disable --now "$unit" >/dev/null 2>&1 || true
    rm -f "/etc/systemd/system/$unit"
    remove_dropins "$unit"
    systemctl daemon-reload
  elif [ -e /etc/fstab ]; then
    fstab_without >/etc/fstab.excalibase-new && cat /etc/fstab.excalibase-new >/etc/fstab && rm -f /etc/fstab.excalibase-new
  fi
  if mounted && ! umount "$root"; then
    echo "app-registry-disk.sh: $root is in use and stays mounted until the registry stops (compose stop app-registry); it will not be mounted again at boot" >&2
    exit 1
  fi
  echo "app-registry-disk.sh: $root is unmounted and no longer part of this host's boot; $disk_file is kept"
  exit 0
fi

command -v mkfs.ext4 >/dev/null 2>&1 || { echo "app-registry-disk.sh: mkfs.ext4 not found; install e2fsprogs" >&2; exit 1; }
command -v losetup >/dev/null 2>&1 || { echo "app-registry-disk.sh: losetup not found; install util-linux" >&2; exit 1; }
# Whoever can write the directory above could swap the disk's file or its mount point for their own.
parent=$(dirname "$root")
[ -d "$parent" ] || { echo "app-registry-disk.sh: $parent does not exist; make it first, owned by root" >&2; exit 2; }
case $(stat -c %u:%A "$parent") in
  0:?????-??-?) ;;
  *) echo "app-registry-disk.sh: $parent must be owned by root and writable by nobody else; use a root under a directory like /var/lib" >&2; exit 2 ;;
esac
# Only a directory made for this: absent, empty, or already this mount.
if [ -e "$root" ] && ! mounted && [ -n "$(ls -A "$root" 2>/dev/null)" ]; then
  echo "app-registry-disk.sh: $root exists and holds files; a filesystem would be mounted over them. Use an empty directory." >&2; exit 2
fi
# Root's own while nothing is mounted: the registry's user cannot write under the mount point if the mount is ever missing.
mounted || install -d -m 0755 -o 0 -g 0 "$root"
if [ ! -e "$disk_file" ]; then
  # Under another name until it holds a filesystem, so a stopped run never leaves a blank file to mount.
  rm -f "$disk_file.new"
  ( umask 077; truncate -s "$size" "$disk_file.new" )
  mkfs.ext4 -q -F -m 0 -E "root_owner=$uid:$gid" "$disk_file.new"
  mv "$disk_file.new" "$disk_file"
  echo "app-registry-disk.sh: made $disk_file ($size)"
fi

if with_systemd; then
  unit=$(systemd-escape -p --suffix=mount "$root")
  cat >"/etc/systemd/system/$unit" <<UNIT
[Unit]
Description=Excalibase app registry disk (capped, nosuid, nodev, noexec)
Before=$waits

[Mount]
What=$disk_file
Where=$root
Type=ext4
Options=$options

[Install]
WantedBy=local-fs.target
UNIT
  # The engine waits for the mount but starts without it: the registry's own check then fails and nothing else does.
  # zot may still start; it cannot write the bare, root-owned mount point.
  remove_dropins "$unit"
  dropin=$(dropin_for "$unit")
  install -d "$(dirname "$dropin")"
  printf '[Unit]\nWants=%s\nAfter=%s\n' "$unit" "$unit" >"$dropin"
  systemctl daemon-reload
  systemctl enable "$unit" >/dev/null
  mounted || systemctl start "$unit"
else
  { fstab_without 2>/dev/null || true; echo "$disk_file $root ext4 $options 0 0"; } >/etc/fstab.excalibase-new
  cat /etc/fstab.excalibase-new >/etc/fstab && rm -f /etc/fstab.excalibase-new
  mounted || mount "$root"
fi

# What is mounted there now, whoever mounted it: this file's filesystem, with every option, or nothing is promised.
# verify_mount begin
verify_mount() {
  # Every mount on the root, as the kernel lists them: a second one stacked over the first is never vouched for.
  mounts=$(findmnt -rn -o TARGET,FSTYPE,SOURCE,OPTIONS | awk -v root="$root" '$1 == root' || true)
  if [ "$(printf '%s' "$mounts" | grep -c .)" -gt 1 ]; then
    echo "app-registry-disk.sh: $root is not $disk_file: more than one filesystem is mounted on it; unmount them and run this again" >&2; return 1
  fi
  set -- $mounts
  if [ "${2-}" != ext4 ]; then
    echo "app-registry-disk.sh: $root is not the ext4 mount of $disk_file (found: ${mounts:-nothing})" >&2; return 1
  fi
  source=$3 options_found=${4-}
  case $source in
    /dev/loop*) ;;
    *) echo "app-registry-disk.sh: $root is mounted from $source, not a loop device, so not $disk_file; unmount it and run this again" >&2; return 1 ;;
  esac
  # What the kernel says the loop device reads from, not a search of the loop devices by the file.
  backing=$(losetup -nO BACK-FILE "$source" 2>/dev/null || true)
  if [ -z "$backing" ] || { [ "$backing" != "$disk_file" ] && [ "$(readlink -f -- "$backing")" != "$(readlink -f -- "$disk_file")" ]; }; then
    echo "app-registry-disk.sh: $root is mounted from $source, which is not $disk_file (it reads ${backing:-nothing}); unmount it and run this again" >&2; return 1
  fi
  for needed in nosuid nodev noexec; do
    case ",$options_found," in
      *",$needed,"*) ;;
      *) echo "app-registry-disk.sh: $root is not mounted $needed (options: $options_found); unmount it and run this again" >&2; return 1 ;;
    esac
  done
}
# verify_mount end
verify_mount || exit 1
# The registry's disk check looks for this before zot starts: without the mount it is not there.
[ -e "$root/$marker" ] || { : >"$root/$marker"; chmod 0444 "$root/$marker"; }
# Rootless Podman labels the disk for the container (SELinux), which it can do only to files of its own ids.
if [ -n "$podman_user" ]; then
  for own in "$root/$marker" "$root/lost+found"; do
    [ ! -e "$own" ] || chown "$uid:$gid" "$own"
  done
fi
owner=$(stat -c %u "$root")
[ "$owner" = "$uid" ] || echo "app-registry-disk.sh: warning: $root belongs to uid $owner, not $uid (the file was made for another --uid); the registry must run as $owner" >&2
echo "app-registry-disk.sh: $root is a $(findmnt -n --mountpoint "$root" -o SIZE | tr -d ' ') disk mounted nosuid, nodev, noexec and owned by uid $owner"
