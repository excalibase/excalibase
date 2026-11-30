#!/bin/sh
# Makes the platform database's own role and hands it what the bootstrap superuser built (EXC-910).
# The superuser's password stays with postgres and this one-shot; provisioning gets a URL for the
# role alone, from a volume only it mounts. Safe to run on every start: an install made before
# this existed is taken over the first time, and the password is made once and kept.
set -eu

creds=/creds
role=platform
export PGHOST=postgres PGUSER=excalibase PGDATABASE=excalibase_platform
export PGPASSWORD="${POSTGRES_PASSWORD:?no bootstrap password}"

if [ ! -s "$creds/password" ]; then
  umask 077
  od -An -N32 -tx1 /dev/urandom | tr -d ' \n' >"$creds/password.new"
  mv "$creds/password.new" "$creds/password"
fi
password=$(cat "$creds/password")
case $password in *[!0-9a-f]* | "") echo "platform-db-role: $creds/password is not a hex secret" >&2; exit 1 ;; esac

PLATFORM_ROLE_PASSWORD="$password" psql -X -q -v ON_ERROR_STOP=1 -v role="$role" -f /platform-db-role.sql

umask 077
printf 'postgres://%s:%s@postgres:5432/%s?sslmode=disable' "$role" "$password" "$PGDATABASE" >"$creds/url.new"
# Provisioning runs as uid 1000 and reads this one file.
chown 1000:1000 "$creds/url.new"
mv "$creds/url.new" "$creds/url"
echo "platform-db-role: $role owns $PGDATABASE"
