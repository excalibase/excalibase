#!/usr/bin/env sh
# Studio's help assistant (EXC-1190) takes its key from the optional Secret help-bot-creds, so an install without
# one starts with the assistant off. An operator who sets HELP_BOT_API_KEY under env: keeps it, once.
#
#   sh charts/provisioning/tests/help-bot.sh
set -eu

CHART=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)
BASE="--set studioUrl=https://studio.example.test --set trustedProxyCIDRs=10.42.0.0/16 --set setupToken.existingSecret=first-admin-token"

render() { # shellcheck disable=SC2068
  helm template t "$CHART" $BASE $@
}
fail() { echo "$1" >&2; exit 1; }

out=$(render)
echo "$out" | grep -A5 'name: HELP_BOT_API_KEY' | grep -q 'name: help-bot-creds' || fail "the key is not read from help-bot-creds"
echo "$out" | grep -A5 'name: HELP_BOT_API_KEY' | grep -q 'optional: true' || fail "the Secret is not optional"
out=$(render --set env.HELP_BOT_API_KEY=x)
[ "$(echo "$out" | grep -c 'name: HELP_BOT_API_KEY')" = 1 ] || fail "HELP_BOT_API_KEY appears more than once"
echo "ok: help assistant key"
