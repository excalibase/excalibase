#!/usr/bin/env sh
# EXC-899: the egress limiter image holds tc and nothing a stolen NET_ADMIN could be turned into,
# and tc in it really sets the token bucket on another container's interface.
#
#   sh deploy/egress-limiter/tests/limiter_image_test.sh <limiter image> <target image>
# The target is any image that can sleep (the single-host tests use alpine).
set -eu

IMAGE=${1:?usage: limiter_image_test.sh <limiter image> <target image>}
TARGET_IMAGE=${2:?usage: limiter_image_test.sh <limiter image> <target image>}
NAME="exc899-limiter-target-$$"
FAILURES=0
pass() { printf '   PASS %s\n' "$*"; }
fail() { printf '   FAIL %s\n' "$*"; FAILURES=$((FAILURES + 1)); }
cleanup() { docker rm -f "$NAME" > /dev/null 2>&1 || true; }
trap cleanup EXIT

for program in sh bash busybox ash apk wget curl; do
  if docker run --rm --entrypoint "$program" "$IMAGE" --help > /dev/null 2>&1; then
    fail "the image runs $program"
  else
    pass "the image has no $program"
  fi
done

if docker run --rm --entrypoint tc "$IMAGE" -V > /dev/null 2>&1; then pass "tc runs"; else fail "tc does not run"; fi

docker run -d --name "$NAME" "$TARGET_IMAGE" sleep 120 > /dev/null
# The flags the platform runs it with, and the command the engine proxy admits.
if docker run --rm --network "container:$NAME" --cap-drop ALL --cap-add NET_ADMIN --security-opt no-new-privileges \
  --read-only --user 0 --entrypoint tc "$IMAGE" qdisc replace dev eth0 root tbf rate 1000000bit burst 32kbit latency 400ms; then
  pass "tc sets the bucket"
else
  fail "tc could not set the bucket"
fi
shown=$(docker run --rm --network "container:$NAME" --cap-drop ALL --cap-add NET_ADMIN --user 0 --entrypoint tc "$IMAGE" qdisc show dev eth0)
case $shown in
  *"tbf"*"rate 1Mbit"*) pass "the target's interface now has a 1 Mbit tbf: $shown" ;;
  *) fail "no 1 Mbit tbf on the target: $shown" ;;
esac

[ "$FAILURES" -eq 0 ] || { echo "$FAILURES check(s) failed" >&2; exit 1; }
echo PASS
