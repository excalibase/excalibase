#!/bin/sh
# Makes the disk the registry of built images keeps them on (EXC-677): a file of a fixed size holding an
# ext4 filesystem, mounted nosuid, nodev and noexec. The registry cannot grow past it, so builds cannot
# fill this host's disk. The file is sparse: it takes space only as images arrive. Docker cannot mount a
# file itself, so run this as root, once, before init.sh --app-registry; it is safe to run again and
# never formats a file that is already there. Docker only for now.
#
#   sudo ./app-registry-disk.sh [--root /var/lib/excalibase-app-registry] [--size 20G] [--uid 1000]
#   sudo ./app-registry-disk.sh --remove [--root /var/lib/excalibase-app-registry]
#
# --size is whole gigabytes, 1G or more, and is read only when the file is made. To grow it later: stop
# the registry, --remove, `truncate -s <new size> <root>.img`, `e2fsck -f <root>.img`, `resize2fs <root>.img`,
# then run this again.
# --uid owns the filesystem's root: the user the registry runs as (1000 in compose.app-registry.yaml).
# --remove unmounts the disk and takes back what this script put into the host's boot (the mount unit and
# Docker's ordering after it, or the fstab line). <root>.img and the images in it stay; delete the file to
# free the space. Docker only waits for the mount, never requires it: a disk that does not mount leaves
# Docker starting and the registry alone down, and --remove is the way out if you want it gone.
set -eu

root=/var/lib/excalibase-app-registry
size=20G
uid=1000
remove=
marker=.excalibase-registry-disk
options=loop,nosuid,nodev,noexec
while [ $# -gt 0 ]; do
  case $1 in
    --root) root=${2-}; shift 2 ;;
    --size) size=${2-}; shift 2 ;;
    --uid) uid=${2-}; shift 2 ;;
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
[ "$(id -u)" = 0 ] || { echo "app-registry-disk.sh: run as root" >&2; exit 1; }

disk_file=$root.img
# One drop-in per disk, named after its mount unit: a second --root, or its --remove, leaves the first one's ordering alone.
dropin_for() { echo "/etc/systemd/system/docker.service.d/excalibase-app-registry-${1%.mount}.conf"; }
mounted() { findmnt -n --mountpoint "$root" -o SOURCE >/dev/null 2>&1; }
with_systemd() { command -v systemctl >/dev/null 2>&1 && [ -d /run/systemd/system ]; }
fstab_without() { awk -v file="$disk_file" -v dir="$root" '!($1 == file && $2 == dir)' /etc/fstab; }

if [ -n "$remove" ]; then
  if with_systemd; then
    unit=$(systemd-escape -p --suffix=mount "$root")
    systemctl disable --now "$unit" >/dev/null 2>&1 || true
    rm -f "/etc/systemd/system/$unit" "$(dropin_for "$unit")"
    systemctl daemon-reload
  elif [ -e /etc/fstab ]; then
    fstab_without >/etc/fstab.excalibase-new && cat /etc/fstab.excalibase-new >/etc/fstab && rm -f /etc/fstab.excalibase-new
  fi
  if mounted && ! umount "$root"; then
    echo "app-registry-disk.sh: $root is in use and stays mounted until the registry stops (docker compose stop app-registry); it will not be mounted again at boot" >&2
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
  mkfs.ext4 -q -F -m 0 -E "root_owner=$uid:$uid" "$disk_file.new"
  mv "$disk_file.new" "$disk_file"
  echo "app-registry-disk.sh: made $disk_file ($size)"
fi

if with_systemd; then
  unit=$(systemd-escape -p --suffix=mount "$root")
  cat >"/etc/systemd/system/$unit" <<UNIT
[Unit]
Description=Excalibase app registry disk (capped, nosuid, nodev, noexec)
Before=docker.service

[Mount]
What=$disk_file
Where=$root
Type=ext4
Options=$options

[Install]
WantedBy=local-fs.target
UNIT
  # Docker waits for the mount but starts without it: the registry's own check keeps zot down then, nothing else.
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
found=$(findmnt -n --mountpoint "$root" -o FSTYPE,OPTIONS || true)
case $found in
  ext4\ *) ;;
  *) echo "app-registry-disk.sh: $root is not the ext4 mount of $disk_file (found: ${found:-nothing})" >&2; exit 1 ;;
esac
source=$(findmnt -n --mountpoint "$root" -o SOURCE)
if ! losetup -j "$disk_file" | cut -d: -f1 | grep -qxF -- "$source"; then
  echo "app-registry-disk.sh: $root is mounted from $source, which is not $disk_file; unmount it and run this again" >&2; exit 1
fi
for needed in nosuid nodev noexec; do
  case ",${found#ext4 }," in
    *",$needed,"*) ;;
    *) echo "app-registry-disk.sh: $root is not mounted $needed (options: ${found#ext4 }); unmount it and run this again" >&2; exit 1 ;;
  esac
done
# The registry's disk check looks for this before zot starts: without the mount it is not there.
[ -e "$root/$marker" ] || { : >"$root/$marker"; chmod 0444 "$root/$marker"; }
owner=$(stat -c %u "$root")
[ "$owner" = "$uid" ] || echo "app-registry-disk.sh: warning: $root belongs to uid $owner, not $uid (the file was made for another --uid); the registry must run as $owner" >&2
echo "app-registry-disk.sh: $root is a $(findmnt -n --mountpoint "$root" -o SIZE | tr -d ' ') disk mounted nosuid, nodev, noexec and owned by uid $owner"
