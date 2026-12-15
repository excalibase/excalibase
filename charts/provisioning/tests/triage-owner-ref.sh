#!/usr/bin/env sh
# With FEATURE_BEHAVIOURREVIEW on, provisioning refuses to start without TRIAGE_OWNER_REF_KEY (32 or more
# characters), so the chart refuses to render without triageOwnerRef.existingSecret while the flag is on, and
# passes that Secret's key through. The chart never makes the key: a value drawn while rendering would change on
# every render under helm template, Argo CD and Flux, and every stored owner reference would break with it.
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
count() { grep -c 'name: TRIAGE_OWNER_REF_KEY' || true; }

# Flag off (the default): nothing is added.
render | grep -q TRIAGE_OWNER_REF_KEY && fail "TRIAGE_OWNER_REF_KEY set while the flag is off"

# Flag on, no Secret named: the render stops and names the value to set.
# shellcheck disable=SC2086
if out=$(render $ON 2>&1); then fail "rendered with the flag on and no triageOwnerRef.existingSecret"; fi
echo "$out" | grep -q 'triageOwnerRef.existingSecret' || fail "the refusal does not name triageOwnerRef.existingSecret: $out"

# Flag on with the operator's Secret: that Secret and key are the env, once.
out=$(render $ON --set triageOwnerRef.existingSecret=mine --set triageOwnerRef.existingSecretKey=k)
echo "$out" | grep -A5 'name: TRIAGE_OWNER_REF_KEY' | grep -q 'name: mine' || fail "the named Secret is not used"
echo "$out" | grep -A5 'name: TRIAGE_OWNER_REF_KEY' | grep -q 'key: k$' || fail "the named key is not used"
[ "$(echo "$out" | count)" = 1 ] || fail "TRIAGE_OWNER_REF_KEY appears more than once"
echo "$out" | grep -q 'kind: Secret' && fail "the chart renders a Secret"

# Nothing in the render is drawn at random: two renders are the same.
[ "$(render $ON --set triageOwnerRef.existingSecret=mine | sha256sum)" = "$(render $ON --set triageOwnerRef.existingSecret=mine | sha256sum)" ] \
  || fail "two renders differ: something is drawn at random"

# The operator's own env entry is kept and not doubled by the Secret's.
out=$(render $ON --set triageOwnerRef.existingSecret=mine --set-string env.TRIAGE_OWNER_REF_KEY=from-env)
[ "$(echo "$out" | count)" = 1 ] || fail "TRIAGE_OWNER_REF_KEY appears more than once beside the operator's env entry"
render $ON --set-string env.TRIAGE_OWNER_REF_KEY=from-env >/dev/null || fail "an env entry should stand in for the Secret"

# Flag off with a Secret named (an install from before): still passed through.
out=$(render --set triageOwnerRef.existingSecret=mine)
echo "$out" | grep -A5 'name: TRIAGE_OWNER_REF_KEY' | grep -q 'name: mine' || fail "an existing Secret is no longer passed with the flag off"

echo "triage owner ref cases passed"
