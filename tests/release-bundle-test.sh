#!/usr/bin/env bash
# scripts/check-release-bundle.sh and scripts/bump-bundle-tag.sh (EXC-1093): the single-host bundle a release
# ships must name the release in every ${TAG:-x.y.z} default and in the docs, and every first-party image of
# that release must exist in the registry. The registry is a stand-in: STUB_MISSING lists "image:version"
# answers of "not found" (exit 3), STUB_ERROR one answer of any other failure (exit 1).
set -eu
here="$(cd "$(dirname "$0")" && pwd)"
repo="$here/.."
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
fail=0

cat > "$work/inspect" <<'S'
#!/usr/bin/env bash
echo "$1" >> "$CALLS"
case " ${STUB_MISSING:-} " in *" $1 "*) exit 3 ;; esac
[ "${STUB_ERROR:-}" = "$1" ] && exit 1
echo "sha256:$(printf 'a%.0s' $(seq 64))"
S
chmod +x "$work/inspect"

fresh() { # fresh <dir>: a copy of the bundle files the scripts read
  rm -rf "$1"; mkdir -p "$1/deploy/single-host" "$1/docs/deployment"
  cp "$repo"/deploy/single-host/compose*.yaml "$1/deploy/single-host/"
  cp "$repo/docs/deployment/docker-local.md" "$1/docs/deployment/"
}
check() { # check <root> <version> -> status in $status, output in $out
  CALLS="$work/calls"; : > "$CALLS"; export CALLS
  status=0
  out=$(BUNDLE_ROOT="$1" INSPECT_DIGEST="$work/inspect" bash "$repo/scripts/check-release-bundle.sh" "$2" 2>&1) || status=$?
}
expect_fail() { # expect_fail <label> <needle>
  [ "$status" -ne 0 ] || { echo "FAIL $1: passed, want a failure"; fail=1; return; }
  printf '%s' "$out" | grep -qF -- "$2" || { echo "FAIL $1: output lacks '$2': $out"; fail=1; }
}
expect_pass() {
  [ "$status" -eq 0 ] || { echo "FAIL $1: want pass, got $status: $out"; fail=1; }
}

# The tags the bundle carries today are older than the release: the check names the lines.
fresh "$work/a"
cur=$(grep -o '\${TAG:-[0-9.]*}' "$work/a/deploy/single-host/compose.yaml" | head -1 | sed 's/.*:-//; s/}//')
check "$work/a" 9.9.9
expect_fail "stale default" "compose.yaml"
expect_fail "stale default names the number" "$cur"

# After the bump the same copy passes, and every first-party image was asked for at the release.
bash "$repo/scripts/bump-bundle-tag.sh" 9.9.9 "$work/a"
check "$work/a" 9.9.9
expect_pass "after bump"
for img in provisioning studio excalibase-auth excalibase-graphql excalibase-watcher-go deno-runtime; do
  grep -qx "docker.io/excalibase/$img:9.9.9" "$CALLS" || { echo "FAIL images: $img:9.9.9 was not looked up"; fail=1; }
done
if grep -rho '\${TAG:-[0-9.]*}' "$work/a/deploy/single-host" | grep -qv '9\.9\.9'; then echo "FAIL bump: a default is left at another version"; fail=1; fi
grep -q 'TAG.*(`9.9.9`)' "$work/a/docs/deployment/docker-local.md" || { echo "FAIL bump: docker-local.md not bumped"; fail=1; }

# Today's v1.10.1: the compose is right but an image was never retagged.
STUB_MISSING="docker.io/excalibase/excalibase-auth:9.9.9" check "$work/a" 9.9.9
expect_fail "missing auth" "excalibase-auth:9.9.9"
STUB_MISSING="docker.io/excalibase/excalibase-graphql:9.9.9 docker.io/excalibase/excalibase-watcher-go:9.9.9" check "$work/a" 9.9.9
expect_fail "missing graphql" "excalibase-graphql:9.9.9"
expect_fail "missing watcher is reported too" "excalibase-watcher-go:9.9.9"

# An outage is not "missing", and is not a pass either.
STUB_ERROR="docker.io/excalibase/studio:9.9.9" check "$work/a" 9.9.9
expect_fail "registry error" "studio:9.9.9"

# Mutation: one default left behind, or the docs number left behind, is red.
fresh "$work/b"; bash "$repo/scripts/bump-bundle-tag.sh" 9.9.9 "$work/b"
sed -i '0,/\${TAG:-9.9.9}/s//${TAG:-1.8.3}/' "$work/b/deploy/single-host/compose.yaml"
check "$work/b" 9.9.9
expect_fail "one line stale" "1.8.3"
fresh "$work/c"; bash "$repo/scripts/bump-bundle-tag.sh" 9.9.9 "$work/c"
sed -i 's/(`9.9.9`)/(`1.8.3`)/' "$work/c/docs/deployment/docker-local.md"
check "$work/c" 9.9.9
expect_fail "docs stale" "docker-local.md"

# A version that is not a release number is refused before anything is read.
check "$work/a" v9.9.9
expect_fail "v prefix" "version"
status=0; bash "$repo/scripts/bump-bundle-tag.sh" 9.9 "$work/a" >/dev/null 2>&1 || status=$?
[ "$status" -ne 0 ] || { echo "FAIL bump accepted 9.9"; fail=1; }

# The checked-in bundle names one version in every file (what main ships).
want=$(grep -rho '\${TAG:-[0-9.]*}' "$repo/deploy/single-host"/compose*.yaml | sort -u | sed 's/.*:-//; s/}//')
[ "$(printf '%s\n' "$want" | wc -l)" -eq 1 ] || { echo "FAIL repo bundle names several versions: $want"; fail=1; }
check "$repo" "$want"
printf '%s' "$out" | grep -q "compose" && { echo "FAIL repo bundle: $out"; fail=1; }

# The chart half of a release: the Helm index must list the version (appVersion alone is not it).
cat > "$work/index.yaml" <<'Y'
apiVersion: v1
entries:
  excalibase-platform:
  - apiVersion: v2
    appVersion: 1.10.2
    version: 1.10.0
  - apiVersion: v2
    appVersion: 1.10.1
    version: 1.9.0
  - apiVersion: v2
    version: 1.10.10
Y
chart() { status=0; out=$(INDEX_URL="file://$work/index.yaml" TRIES=2 SLEEP_SECONDS=0 bash "$repo/scripts/check-chart-published.sh" "$1" 2>&1) || status=$?; }
chart 1.10.0; expect_pass "chart listed"
chart 1.10.1; expect_fail "chart only as appVersion or a longer number" "not in the Helm index"
chart 1.10; expect_fail "chart short version" "version"

[ "$fail" -eq 0 ] && echo "release bundle tests passed"
exit "$fail"
