#!/usr/bin/env bash
# scripts/release-plan.sh (EXC-1093): which images, at which digests, a Release run will tag.
# A stand-in registry: have <ref> <digest> makes a reference exist; anything else is "not found" (exit 3);
# STUB_ERROR=<ref> answers an outage (exit 1).
set -eu
here="$(cd "$(dirname "$0")" && pwd)"
script="$here/../scripts/release-plan.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
fail=0
dg() { printf 'sha256:%s' "$(printf '%s' "$1" | sha256sum | cut -c1-64)"; }

cat > "$work/inspect" <<'S'
#!/usr/bin/env bash
[ "${STUB_ERROR:-}" = "$1" ] && { echo "boom" >&2; exit 1; }
file="$STUB_DIR/$(printf '%s' "$1" | tr '/:' '__')"
[ -f "$file" ] || exit 3
cat "$file"
S
chmod +x "$work/inspect"
have_hub() { mkdir -p "$STUB_DIR"; dg "$1" > "$STUB_DIR/$(printf '%s' "$1" | tr '/:' '__')"; }
registry() { # registry <fresh|reset>: the stand-in knows main and 1.10.0 for all six images, nothing at 1.10.1
  export STUB_DIR="$work/reg"; rm -rf "$STUB_DIR"; mkdir -p "$STUB_DIR"
  for img in provisioning studio excalibase-auth excalibase-graphql excalibase-watcher-go deno-runtime; do
    have_hub "excalibase/$img:main"; have_hub "excalibase/$img:1.10.0"
  done
}
run() { # run <services> <carry_from> [version] -> status, $out, plan in $work/plan
  status=0; : > "$work/plan"
  out=$(VERSION="${3:-1.10.1}" SOURCE_TAG=main SERVICES="$1" CARRY_FROM="$2" MOVE_MAJOR_LATEST=true TAGS="1.10.1 1.10 1 latest" \
    INSPECT="$work/inspect" GITHUB_STEP_SUMMARY="$work/summary" bash "$script" "$work/plan" 2>&1) || status=$?
}
expect_ok() { [ "$status" -eq 0 ] || { echo "FAIL $1: want ok, got $status: $out"; fail=1; }; }
expect_err() { # expect_err <label> <needle>
  [ "$status" -ne 0 ] || { echo "FAIL $1: passed, want an error"; fail=1; return; }
  printf '%s' "$out" | grep -qF -- "$2" || { echo "FAIL $1: output lacks '$2': $out"; fail=1; }
}
lines() { grep -c . "$work/plan" || true; }

# A patch of two images with carry_from: six images in the plan, four of them at the 1.10.0 digests.
registry
run provisioning,studio 1.10.0
expect_ok "patch with carry"
[ "$(lines)" -eq 6 ] || { echo "FAIL carry: want 6 plan lines, got $(lines)"; cat "$work/plan"; fail=1; }
for img in excalibase-auth excalibase-graphql excalibase-watcher-go deno-runtime; do
  grep -qx "excalibase/$img $(dg "excalibase/$img:1.10.0") 1.10.1 1.10 1 latest" "$work/plan" || { echo "FAIL carry: $img not from :1.10.0"; fail=1; }
done
for img in provisioning studio; do
  grep -qx "excalibase/$img $(dg "excalibase/$img:main") 1.10.1 1.10 1 latest" "$work/plan" || { echo "FAIL carry: $img not from main"; fail=1; }
done

# Without carry_from the plan is only what was named (what a full build does).
run provisioning,studio ""
expect_ok "no carry"
[ "$(lines)" -eq 2 ] || { echo "FAIL no carry: want 2 plan lines, got $(lines)"; fail=1; }

# A named service is never also carried.
run provisioning,studio,excalibase-auth,excalibase-graphql,excalibase-watcher-go,deno-runtime 1.10.0
expect_ok "all named"
[ "$(lines)" -eq 6 ] || { echo "FAIL all named: want 6, got $(lines)"; fail=1; }
grep -c "^excalibase/excalibase-auth " "$work/plan" | grep -qx 1 || { echo "FAIL all named: auth twice"; fail=1; }

# A carried image missing from the previous release is an error naming it, before anything moves.
registry; rm "$STUB_DIR/$(printf '%s' excalibase/excalibase-auth:1.10.0 | tr '/:' '__')"
run provisioning,studio 1.10.0
expect_err "carry source missing" "excalibase/excalibase-auth:1.10.0"

# A carried image that already exists at the new version: the existing refusal, kept.
registry; have_hub excalibase/excalibase-graphql:1.10.1
run provisioning,studio 1.10.0
expect_err "carry target exists" "excalibase/excalibase-graphql:1.10.1 already exists"

# A named image that already exists at the new version: refused as before.
registry; have_hub excalibase/provisioning:1.10.1
run provisioning,studio 1.10.0
expect_err "target exists" "excalibase/provisioning:1.10.1 already exists"

# A source tag that is missing: refused as before.
registry; rm "$STUB_DIR/$(printf '%s' excalibase/studio:main | tr '/:' '__')"
run provisioning,studio ""
expect_err "source missing" "could not resolve excalibase/studio:main"

# An outage is not "missing".
registry
STUB_ERROR=excalibase/excalibase-auth:1.10.0 run provisioning,studio 1.10.0
expect_err "registry error" "excalibase-auth"

# carry_from must be a release number: a tag like main would carry unreleased bits.
registry
run provisioning,studio main
expect_err "carry_from not a version" "carry_from"

# The native image of an engine release is still planned (behaviour moved out of the workflow, kept).
registry; have_hub excalibase/excalibase-graphql:main-native
run excalibase-graphql ""
expect_ok "native"
grep -q "^excalibase/excalibase-graphql $(dg excalibase/excalibase-graphql:main-native) 1.10.1-native" "$work/plan" || { echo "FAIL native: line missing"; cat "$work/plan"; fail=1; }

[ "$fail" -eq 0 ] && echo "release plan tests passed"
exit "$fail"
