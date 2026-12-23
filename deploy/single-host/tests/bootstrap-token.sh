#!/usr/bin/env sh
# EXC-1199: platform-db-role.sh keeps the token of the installer's service
# account on a volume of its own. Run in the image the one-shot runs, with the
# capabilities compose gives it and psql stubbed out; nothing else is started.
#
#   sh deploy/single-host/tests/bootstrap-token.sh
set -eu

DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
# EXC-881: CI pulls Docker Hub images from its mirror (IMAGE_MIRROR); unset, the names are unchanged.
# shellcheck disable=SC1091
. "$DIR/../../ci/mirror-images.sh"
ENGINE=${1:-docker}
# shellcheck disable=SC2016
exec "$ENGINE" run --rm --network none --cap-drop ALL --cap-add CHOWN --security-opt no-new-privileges:true \
  --tmpfs /creds --tmpfs /bootstrap-token \
  -e POSTGRES_PASSWORD=unused \
  -v "$DIR/../platform-db-role.sh:/platform-db-role.sh:ro" \
  --entrypoint sh "$(mirror_ref docker.io/library/postgres:17-alpine)" -c '
set -u
mkdir -p /tmp/stub
printf "#!/bin/sh\nexit 0\n" > /tmp/stub/psql && chmod +x /tmp/stub/psql
FAILED=0
T=/bootstrap-token/token
run() { PATH=/tmp/stub:$PATH sh /platform-db-role.sh >/tmp/out 2>&1 || { echo "FAIL $1: exit $?"; cat /tmp/out; FAILED=1; }; }
is() { if [ "$2" = "$3" ]; then echo "  ok   $1"; else echo "  FAIL $1: $2, want $3"; FAILED=1; fi; }
shape() { stat -c "%s %u %a" $T 2>/dev/null; }
mark() { stat -c "%i %Y" $T 2>/dev/null; }
run "first start"
is "made: 64 characters, owned by the user provisioning runs as, 0600" "$(shape)" "64 1000 600"
is "nothing left beside it" "$(ls /bootstrap-token | tr "\n" " ")" "token "
is "not printed" "$(grep -cE "[0-9a-f]{64}" /tmp/out)" 0
first=$(mark)
sleep 1
run "second start"
is "a good token is kept" "$(mark)" "$first"
rm -f $T; : > $T
run "empty file"
is "an empty file is made again" "$(shape)" "64 1000 600"
rm -f $T; printf half > $T
run "half written file"
is "a half written file is made again" "$(shape)" "64 1000 600"
chown 0:0 $T
run "wrong owner"
is "a file provisioning cannot read is made again" "$(shape)" "64 1000 600"
rm -f $T
run "lost"
is "a lost token is made again" "$(shape)" "64 1000 600"
[ $FAILED = 0 ] && echo "bootstrap-token: ok"
exit $FAILED'
