#!/usr/bin/env bash
# scripts/sign-release-images.sh with stand-in cosign and trivy: what gets signed, by what, and what never does.
set -eu
here="$(cd "$(dirname "$0")" && pwd)"
script="$here/../scripts/sign-release-images.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
fail=0
D1=sha256:$(printf 'a%.0s' $(seq 64))
D2=sha256:$(printf 'b%.0s' $(seq 64))

cat > "$work/cosign" <<'S'
#!/usr/bin/env bash
echo "cosign $*" >> "$CALLS"
[ "${COSIGN_FAIL:-}" = "$1" ] && exit 1
# A registry that has not caught up: the first VERIFY_FAILS verify calls answer "no signatures found".
if [ "$1" = verify ] && [ -n "${VERIFY_FAILS:-}" ]; then
  seen=$(cat "$VERIFY_COUNT" 2>/dev/null || echo 0); echo $((seen + 1)) > "$VERIFY_COUNT"
  [ "$seen" -lt "$VERIFY_FAILS" ] && { echo "Error: no signatures found" >&2; exit 10; }
fi
exit 0
S
cat > "$work/trivy" <<'S'
#!/usr/bin/env bash
echo "trivy cwd=$(pwd) $*" >> "$CALLS"
out=""; while [ $# -gt 0 ]; do [ "$1" = --output ] && out=$2; shift; done
echo '{"spdxVersion":"SPDX-2.3"}' > "$out"
S
# A stand-in for `docker buildx imagetools inspect --raw`: INDEX holds what the registry would answer.
cat > "$work/inspect" <<'S'
#!/usr/bin/env bash
printf '%s' "${INDEX:-$DEFAULT_INDEX}"
S
export DEFAULT_INDEX='{"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[{"platform":{"os":"linux","architecture":"amd64"}},{"platform":{"os":"unknown","architecture":"unknown"}}]}'
chmod +x "$work/cosign" "$work/trivy" "$work/inspect"
run() { # run <plan lines> -> status in $status, calls in $CALLS
  CALLS="$work/calls"; : > "$CALLS"; export CALLS
  printf '%b' "$1" > "$work/plan"
  status=0
  COSIGN="$work/cosign" TRIVY="$work/trivy" INSPECT="$work/inspect" GITHUB_REPOSITORY=excalibase/excalibase GITHUB_WORKFLOW_REF=excalibase/excalibase/.github/workflows/release.yml@refs/heads/main \
    RUNNER_TEMP="$work" bash "$script" "$work/plan" >"$work/out" 2>&1 || status=$?
}
check() { [ "$2" = "$3" ] || { echo "FAIL $1: want '$3' got '$2'"; cat "$work/out" "$CALLS"; fail=1; }; }

run "excalibase/provisioning $D1 1.9.1 1.9 1 latest\n"
check "a release is signed by digest" "$(grep -c '^cosign sign ' "$CALLS")" 1
check "signed by digest, never a tag" "$(grep '^cosign sign ' "$CALLS" | grep -c "excalibase/provisioning@$D1")" 1
check "no tag on the signed reference" "$(grep -c ':latest\|:1.9' "$CALLS")" 0
check "keyless needs no key" "$(grep -c -- '--key' "$CALLS")" 0
check "an SBOM is attested" "$(grep -c '^cosign attest .*--type spdxjson' "$CALLS")" 1
check "the SBOM is made from the digest" "$(grep -c "^trivy cwd=.* image .*--format spdx-json.*excalibase/provisioning@$D1" "$CALLS")" 1
check "the SBOM describes the amd64 image, whatever the runner is" "$(grep -c '^trivy .*--platform linux/amd64' "$CALLS")" 1
check "trivy runs outside the checkout, so a trivy.yaml there cannot shape the SBOM" "$(grep -c "^trivy cwd=$work " "$CALLS")" 1
check "the signature is verified against this workflow" "$(grep -c '^cosign verify .*--certificate-identity https://github.com/excalibase/excalibase/.github/workflows/release.yml@refs/heads/main' "$CALLS")" 1
check "verified against GitHub's issuer" "$(grep -c 'token.actions.githubusercontent.com' "$CALLS")" 2
check "exit" "$status" 0

# Only the release workflow, run from main (docs/RELEASING.md step 6), signs; any other ref or file is refused before a call.
for ref in refs/heads/feature refs/heads/release/1.7 refs/tags/v1.9.1 refs/pull/5/merge; do
  CALLS="$work/calls"; : > "$CALLS"; printf 'excalibase/provisioning %s 1.9.1\n' "$D1" > "$work/plan"; status=0
  COSIGN="$work/cosign" TRIVY="$work/trivy" INSPECT="$work/inspect" GITHUB_REPOSITORY=excalibase/excalibase GITHUB_WORKFLOW_REF="excalibase/excalibase/.github/workflows/release.yml@$ref" \
    RUNNER_TEMP="$work" bash "$script" "$work/plan" >"$work/out" 2>&1 || status=$?
  check "signing from $ref is refused" "$status" 1
  check "and nothing was called from $ref" "$(grep -c . "$CALLS")" 0
done
CALLS="$work/calls"; : > "$CALLS"; status=0
COSIGN="$work/cosign" TRIVY="$work/trivy" INSPECT="$work/inspect" GITHUB_REPOSITORY=excalibase/excalibase GITHUB_WORKFLOW_REF="excalibase/excalibase/.github/workflows/ci.yml@refs/heads/main" \
  RUNNER_TEMP="$work" bash "$script" "$work/plan" >"$work/out" 2>&1 || status=$?
check "another workflow file is refused" "$status" 1
COSIGN="$work/cosign" TRIVY="$work/trivy" INSPECT="$work/inspect" GITHUB_REPOSITORY=excalibase/excalibase GITHUB_WORKFLOW_REF="other/repo/.github/workflows/release.yml@refs/heads/main" \
  RUNNER_TEMP="$work" bash "$script" "$work/plan" >"$work/out" 2>&1 && status=0 || status=$?
check "another repository's release.yml is refused" "$status" 1

run "excalibase/provisioning $D1 1.9.1\nexcalibase/provisioning $D1 1.9.1-again\nexcalibase/studio $D2 1.9.1\n"
check "one digest is signed once" "$(grep -c '^cosign sign ' "$CALLS")" 2

run "excalibase/secret-private-thing $D1 1.9.1\nexcalibase/studio $D2 1.9.1\n"
check "an image outside the list is left out" "$(grep -c 'secret-private-thing' "$CALLS")" 0
check "and said so" "$(grep -c 'secret-private-thing' "$work/out")" 1
check "the rest is still signed" "$(grep -c '^cosign sign ' "$CALLS")" 1

INDEX='{"manifests":[{"platform":{"os":"linux","architecture":"amd64"}},{"platform":{"os":"linux","architecture":"arm64"}}]}' run "excalibase/provisioning $D1 1.9.1\n"
check "a multi-arch image is refused: one SBOM cannot describe both" "$status" 1
check "and nothing is signed for it" "$(grep -c '^cosign sign' "$CALLS")" 0
INDEX='{"schemaVersion":2,"config":{}}' run "excalibase/provisioning $D1 1.9.1\n"
check "a single image manifest is fine" "$status" 0

# The platform check fails closed: a failed or empty or odd answer from the registry never ends in a signature.
printf '#!/usr/bin/env bash\nexit 3\n' > "$work/inspect-fails"; chmod +x "$work/inspect-fails"
printf '#!/usr/bin/env bash\nexit 0\n' > "$work/inspect-empty"; chmod +x "$work/inspect-empty"
printf '#!/usr/bin/env bash\necho "<html>rate limited</html>"\n' > "$work/inspect-html"; chmod +x "$work/inspect-html"
printf '#!/usr/bin/env bash\necho "[1,2]"\n' > "$work/inspect-array"; chmod +x "$work/inspect-array"
printf '#!/usr/bin/env bash\necho abc\n' > "$work/jq-odd"; chmod +x "$work/jq-odd"
for name in inspect-fails inspect-empty inspect-html inspect-array; do
  INSPECT_OVERRIDE="$work/$name"; export INSPECT_OVERRIDE
  CALLS="$work/calls"; : > "$CALLS"; printf 'excalibase/provisioning %s 1.9.1\n' "$D1" > "$work/plan"; status=0
  COSIGN="$work/cosign" TRIVY="$work/trivy" INSPECT="$INSPECT_OVERRIDE" GITHUB_REPOSITORY=excalibase/excalibase GITHUB_WORKFLOW_REF=excalibase/excalibase/.github/workflows/release.yml@refs/heads/main \
    RUNNER_TEMP="$work" bash "$script" "$work/plan" >"$work/out" 2>&1 || status=$?
  check "$name: refused" "$status" 1
  check "$name: nothing signed" "$(grep -c '^cosign sign' "$CALLS")" 0
done
unset INSPECT_OVERRIDE
CALLS="$work/calls"; : > "$CALLS"; status=0
JQ="$work/jq-odd" COSIGN="$work/cosign" TRIVY="$work/trivy" INSPECT="$work/inspect" GITHUB_REPOSITORY=excalibase/excalibase GITHUB_WORKFLOW_REF=excalibase/excalibase/.github/workflows/release.yml@refs/heads/main \
  RUNNER_TEMP="$work" bash "$script" "$work/plan" >"$work/out" 2>&1 || status=$?
check "a platform count that is not a number is refused" "$status" 1
check "and nothing is signed for it" "$(grep -c '^cosign sign' "$CALLS")" 0

# A command that reads stdin must not swallow the rest of the plan.
printf '#!/usr/bin/env bash\ncat >/dev/null\necho "cosign $*" >> "$CALLS"\nexit 0\n' > "$work/cosign-greedy"; chmod +x "$work/cosign-greedy"
printf '#!/usr/bin/env bash\ncat >/dev/null\necho "trivy $*" >> "$CALLS"; out=""; while [ $# -gt 0 ]; do [ "$1" = --output ] && out=$2; shift; done; echo {} > "$out"\n' > "$work/trivy-greedy"; chmod +x "$work/trivy-greedy"
printf '#!/usr/bin/env bash\ncat >/dev/null\nprintf "%%s" "$DEFAULT_INDEX"\n' > "$work/inspect-greedy"; chmod +x "$work/inspect-greedy"
CALLS="$work/calls"; : > "$CALLS"; export CALLS; status=0
printf 'excalibase/provisioning %s 1.9.1\nexcalibase/studio %s 1.9.1\nexcalibase/excalibase-auth %s 1.9.1\n' "$D1" "$D2" "$D1" > "$work/plan"
COSIGN="$work/cosign-greedy" TRIVY="$work/trivy-greedy" INSPECT="$work/inspect-greedy" GITHUB_REPOSITORY=excalibase/excalibase GITHUB_WORKFLOW_REF=excalibase/excalibase/.github/workflows/release.yml@refs/heads/main \
  RUNNER_TEMP="$work" bash "$script" "$work/plan" >"$work/out" 2>&1 || status=$?
check "commands that read stdin leave no image unsigned" "$(grep -c '^cosign sign ' "$CALLS")" 3

run "excalibase/provisioning 1.9.1 1.9.1\n"
check "a tag where a digest belongs is refused" "$status" 1
check "nothing was signed" "$(grep -c '^cosign' "$CALLS")" 0

run "excalibase/provisioning $D1 1.9.1\n"; COSIGN_FAIL=sign run "excalibase/provisioning $D1 1.9.1\n"
check "a failed signature fails the release step" "$status" 1

run "excalibase/provisioning $D1 1.9.1\n"
check "dry run is off by default" "$(grep -c '^cosign sign' "$CALLS")" 1
CALLS="$work/calls"; : > "$CALLS"; printf 'excalibase/provisioning %s 1.9.1\n' "$D1" > "$work/plan"
DRY_RUN=1 COSIGN="$work/cosign" TRIVY="$work/trivy" INSPECT="$work/inspect" GITHUB_REPOSITORY=x/y GITHUB_WORKFLOW_REF=x/y/.github/workflows/release.yml@refs/heads/main RUNNER_TEMP="$work" bash "$script" "$work/plan" >"$work/out" 2>&1
check "a dry run signs nothing" "$(grep -c '^cosign' "$CALLS")" 0
check "a dry run says what it would sign" "$(grep -c "would sign excalibase/provisioning@$D1" "$work/out")" 1

# A registry that is slow to show a signature just pushed (Docker Hub, many images in one release) must not
# fail the release: verification is tried again, and the image signed again, before it gives up.
export VERIFY_COUNT="$work/verify-count"; export SIGN_RETRY_SLEEP=0
rm -f "$VERIFY_COUNT"; VERIFY_FAILS=2 run "excalibase/provisioning $D1 1.9.1\n"
check "a signature that shows up late passes" "$status" 0
check "and the image is still verified" "$(grep -c '^cosign verify ' "$CALLS")" 3
rm -f "$VERIFY_COUNT"; VERIFY_FAILS=4 run "excalibase/provisioning $D1 1.9.1\n"
check "a signature that shows up only after a re-sign passes" "$status" 0
check "it was signed again" "$(grep -c '^cosign sign ' "$CALLS")" 2
rm -f "$VERIFY_COUNT"; VERIFY_FAILS=1000 run "excalibase/provisioning $D1 1.9.1\n"
check "a signature that never shows up still fails the release" "$status" 1
check "after a bounded number of tries" "$(grep -c '^cosign sign ' "$CALLS")" 3
check "and the failure is named" "$(grep -c 'no signature found after' "$work/out")" 1
unset VERIFY_FAILS

[ "$fail" -eq 0 ] && echo "sign-release-images tests passed"
exit "$fail"
