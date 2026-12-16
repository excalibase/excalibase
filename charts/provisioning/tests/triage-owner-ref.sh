#!/usr/bin/env sh
# The behaviour review needs TRIAGE_OWNER_REF_KEY (32 or more characters). With no key the server does not offer
# the triage agent's routes and logs the missing key; the chart still renders. With triageOwnerRef.existingSecret
# the chart passes that Secret's key through. The chart never makes the key: a value drawn while rendering would
# change on every render under helm template, Argo CD and Flux, and every stored owner reference would break with it.
#
#   sh charts/provisioning/tests/triage-owner-ref.sh
set -eu

CHART=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)
BASE="--set studioUrl=https://studio.example.test --set trustedProxyCIDRs=10.42.0.0/16 --set setupToken.existingSecret=first-admin-token"

render() { # shellcheck disable=SC2068
  helm template t "$CHART" $BASE $@
}
fail() { echo "$1" >&2; exit 1; }
count() { grep -c 'name: TRIAGE_OWNER_REF_KEY' || true; }

# No Secret named: nothing is added and the chart renders.
render >/dev/null || fail "the chart does not render without a triage owner Secret"
render | grep -q TRIAGE_OWNER_REF_KEY && fail "TRIAGE_OWNER_REF_KEY set with no Secret named"

# The operator's Secret: that Secret and key are the env, once.
out=$(render --set triageOwnerRef.existingSecret=mine --set triageOwnerRef.existingSecretKey=k)
echo "$out" | grep -A5 'name: TRIAGE_OWNER_REF_KEY' | grep -q 'name: mine' || fail "the named Secret is not used"
echo "$out" | grep -A5 'name: TRIAGE_OWNER_REF_KEY' | grep -q 'key: k$' || fail "the named key is not used"
[ "$(echo "$out" | count)" = 1 ] || fail "TRIAGE_OWNER_REF_KEY appears more than once"
echo "$out" | grep -q 'kind: Secret' && fail "the chart renders a Secret"

# Nothing in the render is drawn at random: two renders are the same.
[ "$(render --set triageOwnerRef.existingSecret=mine | sha256sum)" = "$(render --set triageOwnerRef.existingSecret=mine | sha256sum)" ] \
  || fail "two renders differ: something is drawn at random"

# The operator's own env entry is kept and not doubled by the Secret's.
out=$(render --set triageOwnerRef.existingSecret=mine --set-string env.TRIAGE_OWNER_REF_KEY=from-env)
[ "$(echo "$out" | count)" = 1 ] || fail "TRIAGE_OWNER_REF_KEY appears more than once beside the operator's env entry"

echo "triage owner ref cases passed"
