#!/usr/bin/env bash
# Signs every image of a release plan by digest and attaches its SBOM as a signed attestation (EXC-332).
# Usage: sign-release-images.sh PLAN_FILE     PLAN_FILE has one "repository sha256:<digest> tag..." per line, as release.yml writes it.
# Keyless: the signing identity is this workflow's GitHub OIDC token (the job needs `id-token: write`); there is
# no key, secret or account. Each signature is checked straight after, against this workflow's identity.
# Only the release workflow, run from main, may sign (docs/RELEASING.md step 6): any other ref or file is refused.
# The SBOM describes the linux/amd64 image. All promoted images are single-platform amd64 (BuildKit's attestation
# manifest sits beside it); an index with a second real platform is refused, since one SBOM cannot describe both.
# COSIGN, TRIVY and INSPECT name the binaries; DRY_RUN=1 prints what would be signed and calls nothing.
set -eu
plan="${1:?plan file required}"
here="$(cd "$(dirname "$0")" && pwd)"
cosign="${COSIGN:-cosign}"
trivy="${TRIVY:-trivy}"
inspect="${INSPECT:-docker buildx imagetools inspect --raw}"
jq="${JQ:-jq}"
issuer=https://token.actions.githubusercontent.com
: "${GITHUB_WORKFLOW_REF:?GITHUB_WORKFLOW_REF required}" "${GITHUB_REPOSITORY:?GITHUB_REPOSITORY required}"
if [ "$GITHUB_WORKFLOW_REF" != "$GITHUB_REPOSITORY/.github/workflows/release.yml@refs/heads/main" ]; then
  echo "::error::signing runs only from release.yml on main; this is $GITHUB_WORKFLOW_REF"
  exit 1
fi
identity="https://github.com/$GITHUB_WORKFLOW_REF"
work="${RUNNER_TEMP:-${TMPDIR:-/tmp}}"
allowed="$here/signable-images.txt"
done_list=$(mktemp)
trap 'rm -f "$done_list"' EXIT

# The registry can be slow to show a signature or attestation just pushed (Docker Hub keeps them in a shared
# tag, and a release signs up to six images), so "no signatures found" straight after signing is retried: each
# round signs and attests, then checks up to $tries times with a pause. Never ends without a verified signature.
rounds="${SIGN_ROUNDS:-3}"; tries="${VERIFY_TRIES:-3}"; pause="${SIGN_RETRY_SLEEP:-10}"

verified() {
  "$cosign" verify --certificate-identity "$identity" --certificate-oidc-issuer "$issuer" "$1" </dev/null >/dev/null &&
    "$cosign" verify-attestation --type spdxjson --certificate-identity "$identity" --certificate-oidc-issuer "$issuer" "$1" </dev/null >/dev/null
}

sign_and_verify() {
  ref=$1; sbom=$2; round=1
  while [ "$round" -le "$rounds" ]; do
    "$cosign" sign --yes "$ref" </dev/null || return 1
    "$cosign" attest --yes --type spdxjson --predicate "$sbom" "$ref" </dev/null || return 1
    try=1
    while [ "$try" -le "$tries" ]; do
      verified "$ref" && return 0
      echo "::warning::$ref: no signature visible yet (round $round, check $try)"
      try=$((try + 1)); [ "$pause" = 0 ] || sleep "$pause"
    done
    round=$((round + 1))
  done
  return 1
}

while read -r repository digest _; do
  [ -n "${repository:-}" ] || continue
  if ! printf '%s' "$digest" | grep -Eq '^sha256:[0-9a-f]{64}$'; then
    echo "::error::$repository: '$digest' is not a sha256 digest; an image is signed by digest, never by tag"
    exit 1
  fi
  if ! grep -vE '^\s*(#|$)' "$allowed" | grep -qxF "$repository"; then
    echo "::notice::$repository is not in scripts/signable-images.txt; not signed (keyless signing is public)"
    continue
  fi
  grep -qxF "$repository@$digest" "$done_list" && continue
  echo "$repository@$digest" >> "$done_list"
  ref="$repository@$digest"
  if [ "${DRY_RUN:-}" = 1 ]; then
    echo "would sign $ref and attest its SBOM"
    continue
  fi
  # Fail closed: a failed or empty or odd answer from the registry must never end in a signature.
  index=$($inspect "$ref" </dev/null) || { echo "::error::could not read $ref from the registry"; exit 1; }
  platforms=$(printf '%s' "$index" | "$jq" -e 'if type == "object" then [.manifests[]? | select(.platform.os != "unknown")] | length else error("not an object") end') \
    || { echo "::error::$ref: the registry's answer is not an image index or manifest"; exit 1; }
  case "$platforms" in '' | *[!0-9]*) echo "::error::$ref: platform count '$platforms' is not a number"; exit 1 ;; esac
  if [ "$platforms" -gt 1 ]; then
    echo "::error::$ref has $platforms platforms; one SBOM would describe only one of them"
    exit 1
  fi
  sbom="$work/sbom-$(printf '%s' "$ref" | tr '/:@' '___').spdx.json"
  # From RUNNER_TEMP, so a trivy.yaml or .trivyignore in the checkout cannot shape the SBOM (as the CVE scan does).
  (cd "$work" && "$trivy" image --quiet --image-src remote --ignorefile /dev/null --platform linux/amd64 --format spdx-json --output "$sbom" "$ref" </dev/null)
  sign_and_verify "$ref" "$sbom" || { echo "::error::$ref: no signature found after $rounds rounds of signing; the registry never showed it"; exit 1; }
  echo "signed $ref"
done < "$plan"
