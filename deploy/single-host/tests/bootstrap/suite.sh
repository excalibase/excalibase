#!/bin/sh
# In-container half of the single-host bootstrap test (see ../bootstrap.sh).
# Runs /bootstrap.sh against the stubbed curl and asserts which tokens it keeps,
# revokes and re-mints, above all on an install whose stored token predates a
# permission this version adds (EXC-662).
set -u

apk add --no-cache curl jq openssl >/dev/null 2>&1 || { echo "could not install curl/jq/openssl"; exit 1; }

STUB=/stub
mkdir -p "$STUB"
cp /suite/curl "$STUB/curl"
printf '#!/bin/sh\nexit 0\n' > "$STUB/apk"
# Waits are not slept through: a sleep moves a pretend clock on, which `date +%s`
# reads. CLOCK_STEP also moves it on at each read, for a call that takes long.
cat > "$STUB/sleep" <<'SH'
#!/bin/sh
echo $(($(cat /tmp/clock 2>/dev/null || echo 1000) + $1)) > /tmp/clock
SH
cat > "$STUB/date" <<'SH'
#!/bin/sh
now=$(($(cat /tmp/clock 2>/dev/null || echo 1000) + ${CLOCK_STEP:-0}))
echo "$now" > /tmp/clock
echo "$now"
SH
chmod +x "$STUB/curl" "$STUB/apk" "$STUB/sleep" "$STUB/date"
PATH="$STUB:$PATH"
export PATH

# The lists the script under test asks for, read from it so they never drift.
BASE_AUTH=$(sed -n "s/^AUTH_PERMISSIONS='\(.*\)'$/\1/p" /bootstrap.sh)
WANT_GRAPHQL=$(sed -n "s/^GRAPHQL_PERMISSIONS='\(.*\)'$/\1/p" /bootstrap.sh)
OLD_AUTH=$BASE_AUTH
PROVIDERS_GRANT='vault:read:projects/*/auth/providers/*'
CAPTCHA_GRANT='vault:read:projects/*/auth/captcha'
HOOKS_GRANT='vault:read:projects/*/auth/hooks'
MFA_GRANT='vault:read:projects/*/auth/mfa'
WANT_AUTH=$(printf '%s' "$BASE_AUTH" | jq -c --arg grant "$PROVIDERS_GRANT" --arg captcha "$CAPTCHA_GRANT" --arg hooks "$HOOKS_GRANT" --arg mfa "$MFA_GRANT" '. + [$grant, $captcha, $hooks, $mfa]')
export WANT_AUTH WANT_GRAPHQL

# The reader uids the script under test defaults to. The gateway's own token must never share a uid with
# auth's (which can read the platform signing key) or graphql's.
default_uid() { sed -n "s/^$1=\"\${$1:-\([0-9]*\)}\"\$/\1/p" /bootstrap.sh; }
AUTH_UID=$(default_uid AUTH_TOKEN_UID)
GRAPHQL_UID=$(default_uid GRAPHQL_TOKEN_UID)
GW_UID=$(default_uid S3GATEWAY_TOKEN_UID)

CALL_LOG=/tmp/calls.log
OUTPUT=/tmp/case.out
SECRETS_DIR=/tmp/secrets
PROVISIONING_URL=http://provisioning.test:24005
ADMIN_EMAIL=admin@example.test
SETUP_TOKEN=setup-token
export CALL_LOG SECRETS_DIR PROVISIONING_URL ADMIN_EMAIL SETUP_TOKEN
PASSED=0
FAILED=0
CASE=

start() {
  CASE=$1
  unset S3_PUBLIC_URL ME_FAIL VAULT_STATUS REGISTERED LOGIN_FAIL PRINCIPALS_EXIST STORED_AUTH_PERMISSIONS \
    STORED_GRAPHQL_PERMISSIONS LISTING_CODE REVOKE_FAIL ADMIN_PASSWORD DOWN_FOR CLOCK_STEP
  rm -f /tmp/stub-health /tmp/clock
  SIGNING_PRIVATE='{"key":"stored-private-key"}'
  export SIGNING_PRIVATE
  rm -rf "$SECRETS_DIR" /tmp/stub-principal-*
  mkdir -p "$SECRETS_DIR"
}

# installed — an install whose two tokens authenticate; "recorded" also files
# the permission lists this version asks for beside them.
installed() {
  printf 'excb_svc-auth' > "$SECRETS_DIR/auth-token"
  printf 'excb_svc-graphql' > "$SECRETS_DIR/graphql-token"
  if [ "${1:-}" = recorded ]; then
    printf '%s' "$WANT_AUTH" > "$SECRETS_DIR/auth-token.permissions"
    printf '%s' "$WANT_GRAPHQL" > "$SECRETS_DIR/graphql-token.permissions"
  fi
}

run() {
  : > "$CALL_LOG"
  sh /bootstrap.sh > "$OUTPUT" 2>&1
  RC=$?
}

ok() { PASSED=$((PASSED + 1)); echo "  ok   $CASE: $1"; }
bad() {
  FAILED=$((FAILED + 1))
  echo "  FAIL $CASE: $1"
  sed 's/^/       | /' "$OUTPUT"
}
expect_rc() { if [ "$RC" = "$1" ]; then ok "exit $1"; else bad "exit $RC, want $1"; fi; }
called() { grep -q -- "$1" "$CALL_LOG"; }
expect_called() { if called "$1"; then ok "called $1"; else bad "never called $1"; fi; }
expect_not_called() { if called "$1"; then bad "called $1"; else ok "did not call $1"; fi; }
expect_file() {
  if [ "$(cat "$1" 2>/dev/null)" = "$2" ]; then ok "$(basename "$1") = $2"; else bad "$(basename "$1") = $(cat "$1" 2>/dev/null), want $2"; fi
}
expect_recorded() {
  if jq -e --argjson want "$2" 'sort == ($want | sort)' "$SECRETS_DIR/$1.permissions" >/dev/null 2>&1; then
    ok "$1 permissions recorded"
  else
    bad "$1 permissions recorded as $(cat "$SECRETS_DIR/$1.permissions" 2>/dev/null)"
  fi
}

# expect_owned <file> <uid> — only the one container that reads the token can.
expect_owned() {
  GOT=$(stat -c '%a %u' "$SECRETS_DIR/$1" 2>/dev/null)
  if [ "$GOT" = "600 $2" ]; then ok "$1 is 0600 owned by $2"; else bad "$1 is $GOT, want 600 $2"; fi
}

case "$BASE_AUTH" in
  *"$PROVIDERS_GRANT"*) echo "  FAIL svc-auth asks for $PROVIDERS_GRANT with end-user OAuth off"; FAILED=$((FAILED + 1)) ;;
  *) echo "  ok   svc-auth asks for no OAuth provider secret with the flag off" ;;
esac

start "fresh install"
PRINCIPALS_EXIST= REGISTERED=1
export PRINCIPALS_EXIST REGISTERED
run
expect_rc 0
expect_file "$SECRETS_DIR/auth-token" excb_svc-auth-new
expect_file "$SECRETS_DIR/graphql-token" excb_svc-graphql-new
expect_recorded auth-token "$WANT_AUTH"
expect_recorded graphql-token "$WANT_GRAPHQL"
expect_owned auth-token 65532
expect_owned graphql-token 1000
expect_not_called "DELETE"
expect_not_called "NOLIMIT"
if grep -F '/api/auth/tokens {"name":"svc-auth"' "$CALL_LOG" | grep -qF "$PROVIDERS_GRANT"; then
  ok "svc-auth minted with the provider grant"
else bad "svc-auth minted without $PROVIDERS_GRANT"; fi

# A slow machine: provisioning listens only after five minutes (150 checks, 2s apart).
start "provisioning slow to start"
PRINCIPALS_EXIST= REGISTERED=1 DOWN_FOR=150
export PRINCIPALS_EXIST REGISTERED DOWN_FOR
run
expect_rc 0
expect_file "$SECRETS_DIR/auth-token" excb_svc-auth-new
if grep -q "still waiting for provisioning" "$OUTPUT"; then ok "says it is still waiting"; else bad "silent while waiting"; fi

start "provisioning never starts"
DOWN_FOR=100000
export DOWN_FOR
run
expect_rc 1
expect_not_called "/api/auth/register"
if grep -q "did not answer .* after 15 minutes" "$OUTPUT" && grep -q "logs provisioning" "$OUTPUT"; then
  ok "says what to look at"
else bad "no clear message"; fi

# A listener that takes the connection and never answers, asked with the real curl.
start "provisioning accepts and says nothing"
: > /tmp/connections
nc -lk -p 24999 -e sh -c 'echo x >> /tmp/connections; exec /bin/sleep 600' &
SILENT=$!
mv "$STUB/curl" "$STUB/curl.off"
: > "$CALL_LOG"
CLOCK_STEP=300 PROVISIONING_URL=http://127.0.0.1:24999 timeout 60 sh /bootstrap.sh > "$OUTPUT" 2>&1
RC=$?
mv "$STUB/curl.off" "$STUB/curl"
kill "$SILENT"
expect_rc 1
if [ "$(wc -l < /tmp/connections)" -ge 2 ]; then ok "asked again"; else bad "the first check never returned"; fi
if grep -q "did not answer .* after 15 minutes" "$OUTPUT"; then ok "gives up by the clock"; else bad "no give-up message"; fi

start "restart with current tokens"
installed recorded
chmod 0644 "$SECRETS_DIR/auth-token" "$SECRETS_DIR/graphql-token"
run
expect_rc 0
expect_owned auth-token 65532
expect_owned graphql-token 1000
expect_not_called "/api/auth/login"
expect_not_called "/api/auth/register"
expect_file "$SECRETS_DIR/auth-token" excb_svc-auth

start "upgrade without the admin password keeps the old tokens"
installed
run
expect_rc 0
expect_not_called "/api/auth/login"
expect_not_called "/api/auth/register"
expect_not_called "/api/auth/tokens"
expect_file "$SECRETS_DIR/auth-token" excb_svc-auth
if grep -q "WARN: the service tokens" "$OUTPUT"; then ok "warns"; else bad "no warning"; fi

start "upgrade with the admin password re-mints the drifted token only"
installed
ADMIN_PASSWORD=admin-password STORED_AUTH_PERMISSIONS=$OLD_AUTH
export ADMIN_PASSWORD STORED_AUTH_PERMISSIONS
run
expect_rc 0
expect_called "DELETE http://provisioning.test:24005/api/auth/tokens/hash-svc-auth"
expect_not_called "tokens/hash-svc-graphql"
expect_file "$SECRETS_DIR/auth-token" excb_svc-auth-new
expect_file "$SECRETS_DIR/graphql-token" excb_svc-graphql
expect_recorded auth-token "$WANT_AUTH"
expect_recorded graphql-token "$WANT_GRAPHQL"

start "upgrade with the admin password and current tokens records them"
installed
ADMIN_PASSWORD=admin-password
export ADMIN_PASSWORD
run
expect_rc 0
expect_not_called "DELETE"
expect_file "$SECRETS_DIR/auth-token" excb_svc-auth
expect_recorded auth-token "$WANT_AUTH"

start "a recorded list that differs re-mints"
installed recorded
printf '%s' "$OLD_AUTH" > "$SECRETS_DIR/auth-token.permissions"
ADMIN_PASSWORD=admin-password STORED_AUTH_PERMISSIONS=$OLD_AUTH
export ADMIN_PASSWORD STORED_AUTH_PERMISSIONS
run
expect_rc 0
expect_file "$SECRETS_DIR/auth-token" excb_svc-auth-new
expect_recorded auth-token "$WANT_AUTH"

start "an unreadable token listing stops bootstrap"
installed
ADMIN_PASSWORD=admin-password LISTING_CODE=500
export ADMIN_PASSWORD LISTING_CODE
run
if [ "$RC" != 0 ] && ! grep -q "BOOTSTRAP COMPLETE" "$OUTPUT"; then ok "failed"; else bad "exit $RC"; fi
expect_file "$SECRETS_DIR/auth-token" excb_svc-auth

start "a failed revoke stops bootstrap before minting"
installed
ADMIN_PASSWORD=admin-password STORED_AUTH_PERMISSIONS=$OLD_AUTH REVOKE_FAIL=1
export ADMIN_PASSWORD STORED_AUTH_PERMISSIONS REVOKE_FAIL
run
if [ "$RC" != 0 ] && ! grep -q "BOOTSTRAP COMPLETE" "$OUTPUT"; then ok "failed"; else bad "exit $RC"; fi
expect_not_called '/api/auth/tokens {"name":"svc-auth"'

start "a token that no longer authenticates is re-minted"
installed recorded
ME_FAIL=excb_svc-auth ADMIN_PASSWORD=admin-password
export ME_FAIL ADMIN_PASSWORD
run
expect_rc 0
expect_called "DELETE http://provisioning.test:24005/api/auth/tokens/hash-svc-auth"
expect_file "$SECRETS_DIR/auth-token" excb_svc-auth-new
expect_file "$SECRETS_DIR/graphql-token" excb_svc-graphql

start "fresh install with the S3 endpoint on"
PRINCIPALS_EXIST= REGISTERED=1 S3_PUBLIC_URL=https://s3.test
export PRINCIPALS_EXIST REGISTERED S3_PUBLIC_URL
run
expect_rc 0
expect_file "$SECRETS_DIR/s3gateway-token" excb_svc-s3gateway-new
expect_recorded s3gateway-token '["s3gateway:serve"]'
expect_owned s3gateway-token "$GW_UID"

start "fresh install with the S3 endpoint off mints no gateway token"
PRINCIPALS_EXIST= REGISTERED=1
export PRINCIPALS_EXIST REGISTERED
run
expect_rc 0
expect_not_called '"name":"svc-s3gateway"'

start "turning the S3 endpoint on later mints the gateway token and leaves the others"
installed recorded
ADMIN_PASSWORD=admin-password S3_PUBLIC_URL=https://s3.test
export ADMIN_PASSWORD S3_PUBLIC_URL
run
expect_rc 0
expect_file "$SECRETS_DIR/s3gateway-token" excb_svc-s3gateway-new
expect_not_called "tokens/hash-svc-auth"
expect_not_called "tokens/hash-svc-graphql"

start "a restart with the S3 endpoint on and its token current does nothing"
installed recorded
printf 'excb_svc-s3gateway' > "$SECRETS_DIR/s3gateway-token"
printf '["s3gateway:serve"]' > "$SECRETS_DIR/s3gateway-token.permissions"
S3_PUBLIC_URL=https://s3.test
export S3_PUBLIC_URL
run
expect_rc 0
expect_not_called "/api/auth/login"
expect_owned s3gateway-token "$GW_UID"

start "turning the S3 endpoint on later without the admin password leaves auth and graphql running"
installed recorded
S3_PUBLIC_URL=https://s3.test
export S3_PUBLIC_URL
run
expect_rc 0
expect_not_called "/api/auth/login"
expect_not_called "/api/auth/register"
expect_owned auth-token 65532
expect_owned graphql-token 1000
if grep -q 'WARN: the S3 gateway' "$OUTPUT"; then ok "says the gateway token needs ADMIN_PASSWORD"; else bad "no warning about the gateway token"; fi

start "turning the S3 endpoint off revokes the gateway token and removes its files"
installed recorded
printf 'excb_svc-s3gateway' > "$SECRETS_DIR/s3gateway-token"
printf '["s3gateway:serve"]' > "$SECRETS_DIR/s3gateway-token.permissions"
PRINCIPALS_EXIST="svc-auth svc-graphql svc-s3gateway" ADMIN_PASSWORD=admin-password
export PRINCIPALS_EXIST ADMIN_PASSWORD
run
expect_rc 0
expect_called "DELETE .*tokens/hash-svc-s3gateway"
expect_not_called "tokens/hash-svc-auth"
expect_not_called "tokens/hash-svc-graphql"
if [ ! -e "$SECRETS_DIR/s3gateway-token" ] && [ ! -e "$SECRETS_DIR/s3gateway-token.permissions" ]; then ok "gateway token files removed"; else bad "gateway token files remain"; fi

start "turning the S3 endpoint off without the admin password keeps auth and graphql running"
installed recorded
printf 'excb_svc-s3gateway' > "$SECRETS_DIR/s3gateway-token"
printf '["s3gateway:serve"]' > "$SECRETS_DIR/s3gateway-token.permissions"
run
expect_rc 0
expect_not_called "/api/auth/login"

start "the gateway's token reader is a uid of its own"
if [ -n "$GW_UID" ] && [ -n "$AUTH_UID" ] && [ -n "$GRAPHQL_UID" ] && [ "$GW_UID" != "$AUTH_UID" ] && [ "$GW_UID" != "$GRAPHQL_UID" ]; then
  ok "gateway uid $GW_UID differs from auth $AUTH_UID and graphql $GRAPHQL_UID"
else
  bad "gateway uid '$GW_UID' is not distinct from auth '$AUTH_UID' and graphql '$GRAPHQL_UID'"
fi

echo "bootstrap: $PASSED passed, $FAILED failed"
[ "$FAILED" = 0 ]
