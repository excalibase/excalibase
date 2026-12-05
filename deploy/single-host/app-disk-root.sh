#!/bin/sh
# Makes the directory Docker keeps app disks in, on a mount of its own with noexec, nosuid and nodev, so a
# file an app writes to its disk cannot be run (EXC-844). Docker has no per-mount noexec, so every disk is
# a directory here. Run it as root, once, before init.sh --apps; it is safe to run again. Rootless Podman
# needs none of this.
#
#   sudo ./app-disk-root.sh [--root /var/lib/excalibase-app-disks] [--uid 1000] [--env-file .env]
#
# --uid is the user the engine proxy runs as for this (APP_DISK_UID in .env, default 61000): a number with no
# login on this host, because whoever holds it can plant a symlink in the root that Docker follows as root.
# --env-file adds
# APP_DISK_ROOT and COMPOSE_FILE to an install made before this existed, so its next `up` turns it on;
# existing disks become noexec when they are next lowered, since their volumes stay where they were.
set -eu

root=/var/lib/excalibase-app-disks
uid=61000
env_file=
while [ $# -gt 0 ]; do
  case $1 in
    --root) root=$2; shift 2 ;;
    --uid) uid=$2; shift 2 ;;
    --env-file) env_file=$2; shift 2 ;;
    *) echo "app-disk-root.sh: unknown option $1" >&2; exit 2 ;;
  esac
done
case $root in
  /?*) ;;
  *) echo "app-disk-root.sh: --root must be an absolute path below /" >&2; exit 2 ;;
esac
case $root in
  *[!A-Za-z0-9/._-]* | */ | *//* | */./* | */../* | */. | */..) echo "app-disk-root.sh: --root must be a clean path of letters, digits and / . _ -" >&2; exit 2 ;;
esac
case $uid in
  '' | *[!0-9]*) echo "app-disk-root.sh: --uid must be a number" >&2; exit 2 ;;
esac
[ "$(id -u)" = 0 ] || { echo "app-disk-root.sh: run as root" >&2; exit 1; }

# A system directory is never the root: it would be chowned and mounted noexec.
case $root in
  /etc | /etc/* | /usr | /usr/* | /bin | /bin/* | /sbin | /sbin/* | /lib | /lib/* | /lib64 | /lib64/* | /boot | /boot/* | /dev | /dev/* | /proc | /proc/* | /sys | /sys/* | /run | /run/* | /home | /home/* | /root | /root/* | /tmp | /tmp/* | /var | /var/lib | /var/lib/docker | /var/lib/docker/* | /var/lib/containerd | /var/lib/containerd/*)
    echo "app-disk-root.sh: $root is a system directory; use a directory of its own such as /var/lib/excalibase-app-disks" >&2; exit 2 ;;
esac
# Only a directory made for this: absent, empty, or already the mount this script makes.
if [ -e "$root" ] && ! findmnt -n --mountpoint "$root" >/dev/null 2>&1 && [ -n "$(ls -A "$root" 2>/dev/null)" ]; then
  echo "app-disk-root.sh: $root exists and holds files; it would be chowned and mounted noexec. Use an empty directory." >&2; exit 2
fi
# The user that owns the root must not be somebody who logs in.
login=$(getent passwd "$uid" | awk -F: '$7 !~ /(nologin|false)$/ && $7 != "" {print $1}')
if [ -n "$login" ]; then
  echo "app-disk-root.sh: uid $uid is $login, who can log in; use a number no account has (the default is 61000)" >&2; exit 2
fi

install -d -m 0700 -o "$uid" -g 0 "$root"
if command -v systemctl >/dev/null 2>&1 && [ -d /run/systemd/system ]; then
  unit=$(systemd-escape -p --suffix=mount "$root")
  cat >"/etc/systemd/system/$unit" <<UNIT
[Unit]
Description=Excalibase app disks (noexec, nosuid, nodev)
Before=docker.service

[Mount]
What=$root
Where=$root
Type=none
Options=bind,noexec,nosuid,nodev

[Install]
WantedBy=local-fs.target
UNIT
  # Docker starts only with the mount, so a missing mount cannot leave the disk directories executable.
  install -d /etc/systemd/system/docker.service.d
  printf '[Unit]\nRequiresMountsFor=%s\n' "$root" >/etc/systemd/system/docker.service.d/excalibase-app-disks.conf
  systemctl daemon-reload
  systemctl enable "$unit" >/dev/null
  findmnt -n --target "$root" -o TARGET | grep -qx "$root" || systemctl start "$unit"
else
  grep -qs " $root none bind" /etc/fstab || echo "$root $root none bind,noexec,nosuid,nodev 0 0" >>/etc/fstab
  findmnt -n --target "$root" -o TARGET | grep -qx "$root" || mount "$root"
fi
# A bind mount made earlier without the options keeps what it had.
mount -o remount,bind,noexec,nosuid,nodev "$root"
options=$(findmnt -n --target "$root" -o OPTIONS)
for needed in noexec nosuid nodev; do
  case ",$options," in
    *",$needed,"*) ;;
    *) echo "app-disk-root.sh: $root is not mounted $needed (options: $options)" >&2; exit 1 ;;
  esac
done
echo "app-disk-root.sh: $root is mounted noexec, nosuid, nodev and owned by uid $uid"

if [ -n "$env_file" ]; then
  if grep -q '^APP_DISK_ROOT=' "$env_file" && ! grep -qx "APP_DISK_ROOT=$root" "$env_file"; then
    echo "app-disk-root.sh: $env_file already names another APP_DISK_ROOT; fix it by hand" >&2; exit 1
  fi
  if grep -q '^COMPOSE_FILE=' "$env_file" && ! grep -q '^COMPOSE_FILE=.*compose.app-disks.yaml' "$env_file"; then
    echo "app-disk-root.sh: $env_file has a COMPOSE_FILE without compose.app-disks.yaml; add it by hand" >&2; exit 1
  fi
  grep -q '^APP_DISK_ROOT=' "$env_file" || printf 'APP_DISK_ROOT=%s\n' "$root" >>"$env_file"
  grep -q '^APP_DISK_UID=' "$env_file" || printf 'APP_DISK_UID=%s\n' "$uid" >>"$env_file"
  grep -q '^COMPOSE_FILE=' "$env_file" || printf 'COMPOSE_FILE=compose.yaml:compose.app-disks.yaml\n' >>"$env_file"
  echo "app-disk-root.sh: $env_file now names the root; restart the platform with docker compose up -d"
fi
