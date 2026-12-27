#!/usr/bin/env sh
# EXC-881: save pulls from the mirror and keeps the original names; load fills what is missing from it.
#   sh deploy/ci/tests/third-party-images-test.sh
set -u

DIR=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT
mkdir "$WORK/bin"
failed=0

# A docker that records its calls. `image inspect` finds nothing unless FOUND lists the name.
cat > "$WORK/bin/docker" <<'STUB'
#!/usr/bin/env sh
echo "$*" >> "$CALLS"
case "$1" in
  save) shift; [ "$1" = -o ] && : > "$2" ;;
  image) case " ${FOUND:-} " in *" $3 "*) exit 0 ;; *) exit 1 ;; esac ;;
esac
exit 0
STUB
chmod +x "$WORK/bin/docker"
CALLS="$WORK/calls"; export CALLS
PATH="$WORK/bin:$PATH"; export PATH
IMAGE_MIRROR=ghcr.io/excalibase/mirror; export IMAGE_MIRROR

check() { # <name> <condition exit status>
  if [ "$2" -eq 0 ]; then echo "PASS $1"; else echo "FAIL $1"; failed=$((failed + 1)); fi
}

: > "$CALLS"
sh "$DIR/third-party-images.sh" save single-host-fence "$WORK/out.tar.gz" >/dev/null
grep -qx 'pull -q ghcr.io/excalibase/mirror/alpine:3.20' "$CALLS"; check "save pulls a library image from the mirror" $?
grep -qx 'pull -q ghcr.io/excalibase/mirror/docker:29-dind' "$CALLS"; check "save pulls the dind image from the mirror" $?
! grep -E '^pull .*docker\.io' "$CALLS" >/dev/null; check "save pulls nothing from docker.io" $?
grep -qx 'tag ghcr.io/excalibase/mirror/alpine:3.20 docker.io/library/alpine:3.20' "$CALLS"; check "save keeps the original name" $?
grep -E '^save -o .* ghcr.io/excalibase/mirror/alpine:3.20 docker.io/library/alpine:3.20' "$CALLS" >/dev/null; check "save stores both names" $?

: > "$CALLS"
FOUND="docker.io/library/alpine:3.20" sh "$DIR/third-party-images.sh" load single-host-fence "$WORK/out.tar.gz" >/dev/null 2>&1 || true
grep -qx 'pull -q ghcr.io/excalibase/mirror/python:3.12-alpine' "$CALLS"; check "load pulls what is missing from the mirror" $?
! grep -q 'pull -q ghcr.io/excalibase/mirror/alpine:3.20' "$CALLS"; check "load leaves what it found" $?
grep -qx 'tag ghcr.io/excalibase/mirror/python:3.12-alpine docker.io/library/python:3.12-alpine' "$CALLS"; check "load names the pulled image as the code asks" $?

: > "$CALLS"
printf 'some layers that the download cut off' | gzip -c | head -c 30 > "$WORK/cut.tar.gz"
sh "$DIR/third-party-images.sh" load single-host-fence "$WORK/cut.tar.gz" >/dev/null 2>&1; check "a cut-off download does not fail the job" $?
! grep -q '^load ' "$CALLS"; check "a cut-off download is not loaded" $?
grep -qx 'pull -q ghcr.io/excalibase/mirror/alpine:3.20' "$CALLS"; check "a cut-off download is pulled from the mirror instead" $?

: > "$CALLS"
unset IMAGE_MIRROR
sh "$DIR/third-party-images.sh" save single-host-fence "$WORK/out2.tar.gz" >/dev/null
grep -qx 'pull -q docker.io/library/alpine:3.20' "$CALLS"; check "without a mirror save pulls Docker Hub as before" $?
! grep -q '^tag ' "$CALLS"; check "without a mirror nothing is tagged" $?

# pull: what each integration part does for itself (EXC-1343). A docker that can fail one image.
cat > "$WORK/bin/docker" <<'STUB'
#!/usr/bin/env sh
echo "$*" >> "$CALLS"
case "$1 $3" in "pull $FAIL_PULL") echo "no such manifest" >&2; exit 1 ;; esac
exit 0
STUB
printf '#!/usr/bin/env sh\nexit 0\n' > "$WORK/bin/sleep"
chmod +x "$WORK/bin/sleep"
IMAGE_MIRROR=ghcr.io/excalibase/mirror; export IMAGE_MIRROR
FAIL_PULL=none; export FAIL_PULL
PINS="$DIR/../../server-go/internal/testutil/testimages/testimages.go"
pin_of() { sed -n "s|.*\"$1@\(sha256:[0-9a-f]*\)\".*|\1|p" "$PINS"; }
digest=$(pin_of postgres:16-alpine)

: > "$CALLS"
out=$(sh "$DIR/third-party-images.sh" pull go-integration 2>&1); check "pull of a whole set succeeds" $?
grep -qx "pull -q ghcr.io/excalibase/mirror/postgres:16-alpine@$digest" "$CALLS"; check "pull asks by the digest the tests pin" $?
grep -qx "tag ghcr.io/excalibase/mirror/postgres:16-alpine@$digest ghcr.io/excalibase/mirror/postgres:16-alpine" "$CALLS"; check "pull names the mirrored tag" $?
grep -qx "tag ghcr.io/excalibase/mirror/postgres:16-alpine@$digest postgres:16-alpine" "$CALLS"; check "pull keeps the original name" $?
doc=$(pin_of ghcr.io/documentdb/documentdb/documentdb-local:latest)
grep -qx "pull -q ghcr.io/documentdb/documentdb/documentdb-local:latest@$doc" "$CALLS"; check "pull takes the pinned documentdb-local" $?
grep -q "^pull -q ghcr.io/excalibase/mirror/caddy:2.11@sha256:" "$CALLS"; check "a docker.io name finds its pin" $?
listed=$(sh "$DIR/third-party-images.sh" list go-integration | wc -l)
test "$(grep -c '^pull ' "$CALLS")" -eq "$listed"
check "each image is pulled once" $?
! grep -q ryuk "$CALLS"; check "the reaper image is not pulled" $?
echo "$out" | grep -q '^image there after [0-9]* s (pull [0-9]* s): postgres:16-alpine$'; check "pull prints the time of each image" $?
echo "$out" | grep -q '^all images there after [0-9]* s$'; check "pull prints when the last one was there" $?

: > "$CALLS"
sh "$DIR/third-party-images.sh" pull project-image >/dev/null 2>&1
grep -q '^pull -q ghcr.io/excalibase/mirror/excalibase/postgresql@sha256:' "$CALLS"; check "the project image of major 17 can be pulled" $?

: > "$CALLS"
out=$(FAIL_PULL=ghcr.io/excalibase/mirror/alpine:3.20 sh "$DIR/third-party-images.sh" pull single-host-fence 2>&1); rc=$?
test "$rc" -ne 0
check "a pull that keeps failing fails" $?
[ "$(grep -c '^pull -q ghcr.io/excalibase/mirror/alpine:3.20$' "$CALLS")" -eq 3 ]; check "a failed pull is tried three times" $?
echo "$out" | grep -q '^::error::could not pull ghcr.io/excalibase/mirror/alpine:3.20'; check "a failed pull is named in an error line" $?
grep -qx 'pull -q ghcr.io/excalibase/mirror/python:3.12-alpine' "$CALLS"; check "the other images are still pulled" $?

: > "$CALLS"
unset IMAGE_MIRROR
sh "$DIR/third-party-images.sh" pull go-integration >/dev/null 2>&1
grep -qx "pull -q postgres:16-alpine@$digest" "$CALLS"; check "without a mirror pull asks Docker Hub" $?

# check also sees the images a test names through testimages.
sh "$DIR/third-party-images.sh" check >/dev/null 2>&1; check "every image the tests name is listed" $?

[ "$failed" -eq 0 ] || { echo "$failed check(s) failed"; exit 1; }
echo "all third-party image checks passed"
