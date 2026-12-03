#!/bin/sh
# EXC-683: tenants.sh hands its arguments to the provisioning container and nothing else.
set -eu
DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT
fail() { echo "FAIL: $*" >&2; exit 1; }
mkdir "$WORK/bin"
printf '#!/bin/sh\necho "$*" >"%s/call"\nexit "${FAKE_EXIT:-0}"\n' "$WORK" >"$WORK/bin/docker"
chmod +x "$WORK/bin/docker"
run() { PATH="$WORK/bin:$PATH" sh "$DIR/../tenants.sh" "$@"; }

run status
[ "$(cat "$WORK/call")" = "exec excalibase-provisioning /bin/excalibase-provisioning tenants status" ] || fail "status: $(cat "$WORK/call")"
run recreate excalibase-p1-postgres
[ "$(cat "$WORK/call")" = "exec excalibase-provisioning /bin/excalibase-provisioning tenants recreate excalibase-p1-postgres" ] || fail "recreate: $(cat "$WORK/call")"
run recreate --all
grep -q 'recreate --all$' "$WORK/call" || fail "all: $(cat "$WORK/call")"
# The exit code of the check comes through.
set +e
FAKE_EXIT=3 run status
[ $? = 3 ] || fail "status did not pass on the check's exit code"
rm "$WORK/call"
run drop >/dev/null 2>&1
[ $? = 2 ] || fail "an unknown command was run"
[ ! -e "$WORK/call" ] || fail "an unknown command reached the container"
run >/dev/null 2>&1
[ $? = 2 ] || fail "no command was run"
printf '#!/bin/sh\necho "$*" >"%s/podman-call"\n' "$WORK" >"$WORK/bin/podman"
chmod +x "$WORK/bin/podman"
rm -f "$WORK/call"
ENGINE=podman run status
[ "$(cat "$WORK/podman-call")" = "exec excalibase-provisioning /bin/excalibase-provisioning tenants status" ] || fail "podman: $(cat "$WORK/podman-call")"
[ ! -e "$WORK/call" ] || fail "podman ran docker"
echo "tenants-cli: ok"
