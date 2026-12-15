#!/usr/bin/env sh
# With FEATURE_BEHAVIOURREVIEW on, provisioning refuses to start without TRIAGE_OWNER_REF_KEY
# (32 or more characters), so the chart must always supply it while the flag is on: the
# operator's Secret when triageOwnerRef.existingSecret is set, else one the chart makes and keeps.
#
#   sh charts/provisioning/tests/triage-owner-ref.sh
set -eu

CHART=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)
BASE="--set studioUrl=https://studio.example.test --set trustedProxyCIDRs=10.42.0.0/16 --set setupToken.existingSecret=first-admin-token"
ON="--set-string env.FEATURE_BEHAVIOURREVIEW=true"

render() { # shellcheck disable=SC2068
  helm template t "$CHART" $BASE $@
}
fail() { echo "$1" >&2; exit 1; }

# Flag off (the default): nothing is added.
out=$(render)
echo "$out" | grep -q TRIAGE_OWNER_REF_KEY && fail "TRIAGE_OWNER_REF_KEY set while the flag is off"
echo "$out" | grep -q 't-triage-owner-ref' && fail "a key Secret was made while the flag is off"

# Flag on, no Secret named: the env points at the chart's own Secret, which holds a long key.
out=$(render $ON)
echo "$out" | grep -A5 'name: TRIAGE_OWNER_REF_KEY' | grep -q 'name: t-triage-owner-ref' \
  || fail "TRIAGE_OWNER_REF_KEY does not come from the chart's Secret"
echo "$out" | grep -A5 'name: TRIAGE_OWNER_REF_KEY' | grep -q 'key: key' || fail "wrong key name"
secret=$(echo "$out" | awk '/^kind: Secret/{s=1} s&&/triage-owner-ref/{f=1} f&&/^  key: /{print $2; exit}')
length=$(printf '%s' "$secret" | base64 -d | wc -c)
[ "$length" -ge 32 ] || fail "generated key is $length characters, want 32 or more"
echo "$out" | grep -B2 -A6 'name: t-triage-owner-ref' | grep -q 'helm.sh/resource-policy: keep' \
  || fail "the generated Secret is not kept when the release goes"

# Flag on with the operator's Secret: that one is used and none is made.
out=$(render $ON --set triageOwnerRef.existingSecret=mine --set triageOwnerRef.existingSecretKey=k)
echo "$out" | grep -A5 'name: TRIAGE_OWNER_REF_KEY' | grep -q 'name: mine' || fail "the named Secret is not used"
echo "$out" | grep -A5 'name: TRIAGE_OWNER_REF_KEY' | grep -q 'key: k$' || fail "the named key is not used"
echo "$out" | grep -q 't-triage-owner-ref' && fail "a key Secret was made beside the operator's"

# Flag off with the operator's Secret (an install from before): still passed through.
out=$(render --set triageOwnerRef.existingSecret=mine)
echo "$out" | grep -A5 'name: TRIAGE_OWNER_REF_KEY' | grep -q 'name: mine' || fail "an existing Secret is no longer passed with the flag off"

echo "triage owner ref cases passed"
