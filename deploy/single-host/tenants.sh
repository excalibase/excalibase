#!/bin/sh
# EXC-683: tenant containers made before NET_RAW was dropped keep it until they are recreated, and a customer's
# database is never restarted unasked. This asks the provisioning container, which holds the engine proxy's access:
#
#   sh tenants.sh status                  lists them; exits 3 when any holds NET_RAW (usable as a check)
#   sh tenants.sh recreate <container>    one, on the same data, volume, port and networks; undone on any failure
#   sh tenants.sh recreate --all          each in turn; stops at the first failure
#
# A running database restarts for a few seconds; a stopped one stays stopped. ENGINE=podman for rootless Podman,
# where the fence does not apply and nothing is listed.
set -eu

ENGINE=${ENGINE:-docker}
CONTAINER=${PROVISIONING_CONTAINER:-excalibase-provisioning}
case "${1:-}" in
  status | recreate) ;;
  *) echo "usage: sh tenants.sh status | recreate <container> | recreate --all" >&2; exit 2 ;;
esac
exec "$ENGINE" exec "$CONTAINER" /bin/excalibase-provisioning tenants "$@"
