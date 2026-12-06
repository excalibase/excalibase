#!/bin/sh
# Makes the disk the registry of built images keeps them on (EXC-677): a file of a fixed size holding an
# ext4 filesystem, mounted nosuid, nodev and noexec. The registry cannot grow past it, so builds cannot
# fill this host's disk. The file is sparse: it takes space only as images arrive. Docker cannot mount a
# file itself, so run this as root, once, before init.sh --app-registry; it is safe to run again and
# never formats a file that is already there. Docker only: rootless Podman cannot mount one.
#
#   sudo ./app-registry-disk.sh [--root /var/lib/excalibase-app-registry] [--size 20G] [--uid 1000]
#
# --size is whole gigabytes, 1G or more, and is read only when the file is made. To grow it later: stop
# the registry, `truncate -s <new size> <root>.img`, `e2fsck -f <root>.img`, `resize2fs <root>.img`, mount again.
# --uid owns the filesystem's root: the user the registry runs as (1000 in compose.app-registry.yaml).
set -eu

root=/var/lib/excalibase-app-registry
size=20G
uid=1000
marker=.excalibase-registry-disk
options=loop,nosuid,nodev,noexec
while [ $# -gt 0 ]; do
  case $1 in
    --root) root=${2-}; shift 2 ;;
    --size) size=${2-}; shift 2 ;;
    --uid) uid=${2-}; shift 2 ;;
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
command -v mkfs.ext4 >/dev/null 2>&1 || { echo "app-registry-disk.sh: mkfs.ext4 not found; install e2fsprogs" >&2; exit 1; }

disk_file=$root.img
mounted() { findmnt -n --mountpoint "$root" -o SOURCE >/dev/null 2>&1; }
# Only a directory made for this: absent, empty, or already this mount.
if [ -e "$root" ] && ! mounted && [ -n "$(ls -A "$root" 2>/dev/null)" ]; then
  echo "app-registry-disk.sh: $root exists and holds files; a filesystem would be mounted over them. Use an empty directory." >&2; exit 2
fi
install -d -m 0755 "$root"
if [ ! -e "$disk_file" ]; then
  # Under another name until it holds a filesystem, so a stopped run never leaves a blank file to mount.
  rm -f "$disk_file.new"
  ( umask 077; truncate -s "$size" "$disk_file.new" )
  mkfs.ext4 -q -F -m 0 -E "root_owner=$uid:$uid" "$disk_file.new"
  mv "$disk_file.new" "$disk_file"
  echo "app-registry-disk.sh: made $disk_file ($size)"
fi

if command -v systemctl >/dev/null 2>&1 && [ -d /run/systemd/system ]; then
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
  # Docker starts only with the mount, so the registry never writes to the directory under it.
  install -d /etc/systemd/system/docker.service.d
  printf '[Unit]\nRequiresMountsFor=%s\n' "$root" >/etc/systemd/system/docker.service.d/excalibase-app-registry.conf
  systemctl daemon-reload
  systemctl enable "$unit" >/dev/null
  mounted || systemctl start "$unit"
else
  grep -qs "^$disk_file $root ext4 " /etc/fstab || echo "$disk_file $root ext4 $options 0 0" >>/etc/fstab
  mounted || mount "$root"
fi

found=$(findmnt -n --mountpoint "$root" -o FSTYPE,OPTIONS || true)
case $found in
  ext4\ *) ;;
  *) echo "app-registry-disk.sh: $root is not the ext4 mount of $disk_file (found: ${found:-nothing})" >&2; exit 1 ;;
esac
for needed in nosuid nodev noexec; do
  case ",${found#ext4 }," in
    *",$needed,"*) ;;
    *) echo "app-registry-disk.sh: $root is not mounted $needed (options: ${found#ext4 })" >&2; exit 1 ;;
  esac
done
# The registry's one-shot looks for this before zot starts: without the mount it is not there.
[ -e "$root/$marker" ] || { : >"$root/$marker"; chmod 0444 "$root/$marker"; }
echo "app-registry-disk.sh: $root is a $(findmnt -n --mountpoint "$root" -o SIZE | tr -d ' ') disk mounted nosuid, nodev, noexec and owned by uid $uid"
