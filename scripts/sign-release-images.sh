#!/usr/bin/env bash
# Signs every image of a release plan by digest and attaches its SBOM as a signed attestation (EXC-332).
# Usage: sign-release-images.sh PLAN_FILE     PLAN_FILE has one "repository sha256:<digest> tag..." per line, as release.yml writes it.
# Keyless: the signing identity is this workflow's GitHub OIDC token (the job needs `id-token: write`); there is
# no key, secret or account. Each signature is checked straight after, against this workflow's identity.
# COSIGN and TRIVY name the binaries; DRY_RUN=1 prints what would be signed and calls nothing.
set -eu
plan="${1:?plan file required}"
here="$(cd "$(dirname "$0")" && pwd)"
cosign="${COSIGN:-cosign}"
trivy="${TRIVY:-trivy}"
issuer=https://token.actions.githubusercontent.com
identity="https://github.com/${GITHUB_WORKFLOW_REF:?GITHUB_WORKFLOW_REF required}"
work="${RUNNER_TEMP:-${TMPDIR:-/tmp}}"
allowed="$here/signable-images.txt"
done_list=$(mktemp)
trap 'rm -f "$done_list"' EXIT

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
  sbom="$work/sbom-$(printf '%s' "$ref" | tr '/:@' '___').spdx.json"
  "$trivy" image --quiet --image-src remote --format spdx-json --output "$sbom" "$ref"
  "$cosign" sign --yes "$ref"
  "$cosign" attest --yes --type spdxjson --predicate "$sbom" "$ref"
  "$cosign" verify --certificate-identity "$identity" --certificate-oidc-issuer "$issuer" "$ref" >/dev/null
  "$cosign" verify-attestation --type spdxjson --certificate-identity "$identity" --certificate-oidc-issuer "$issuer" "$ref" >/dev/null
  echo "signed $ref"
done < "$plan"
