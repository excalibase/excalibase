#!/bin/sh
# Docker/Podman AIO bootstrap — mirrors the k8s platform-bootstrap Job.
#
# Flow (idempotent, each step checks state and skips if already done):
#   1. wait for provisioning /healthz
#   2. if both service tokens on disk still authenticate and were minted with
#      this version's permission lists, there is nothing to do
#   3. otherwise, on a new install, register the first platform admin with the
#      one-time setup token and print the generated password once, before any
#      step that can fail
#   4. ensure the svc-auth and svc-graphql service principals (and svc-s3gateway while
#      S3_PUBLIC_URL is set) exist and mint one
#      non-expiring capability token each, written to $SECRETS_DIR; a token whose
#      permission list differs from the one below is revoked and re-minted
#   5. check the signing key the vault made when it was initialized
#
# This script signs in as nobody: its calls carry the token of the svc-bootstrap
# service account (EXC-1199, as the Kubernetes Job does, EXC-485), which
# platform-db-role makes and provisioning adopts at start. Staff two-step, which
# holds a password-only admin, does not apply to a service account.
#
# The tokens are FILES, not env vars: auth and graphql re-read them on change,
# so re-minting here does not need the stack restarted. There is no shared
# admin PAT any more.
set -eu

apk add --no-cache curl jq openssl >/dev/null

PROV_URL="${PROVISIONING_URL:-http://provisioning:24005}"
SECRETS_DIR="${SECRETS_DIR:-/var/run/excalibase}"
AUTH_TOKEN_FILE="$SECRETS_DIR/auth-token"
GRAPHQL_TOKEN_FILE="$SECRETS_DIR/graphql-token"
# The gateway's token sits in a volume of its own (S3GATEWAY_SECRETS_DIR) that only the gateway mounts.
S3GATEWAY_SECRETS_DIR="${S3GATEWAY_SECRETS_DIR:-$SECRETS_DIR}"
S3GATEWAY_TOKEN_FILE="$S3GATEWAY_SECRETS_DIR/s3gateway-token"
# Next to each token, the permission list it was minted with, so a restart can
# tell without an admin session that this version asks for the same list.
PERMISSIONS_SUFFIX=.permissions
ADMIN_EMAIL="${ADMIN_EMAIL:?ADMIN_EMAIL is required: the first platform admin address}"
ADMIN_USERNAME="${ADMIN_USERNAME:-admin}"
BOOTSTRAP_TOKEN_FILE="${BOOTSTRAP_TOKEN_FILE:-/bootstrap-token/token}"
# What to run when the installer's own token is not the one provisioning holds.
REFRESH="run 'docker compose up -d --force-recreate provisioning bootstrap' (or 'podman compose ...')"

# Permission lists — keep in sync with charts/platform-aio values.yaml.
AUTH_PERMISSIONS='["vault:read:pki/signing/*","vault:read:projects/*/credentials/auth_admin","projects:info:read","email:send","sessions:end"]'
# End-user sign-in (EXC-662): each project's own Google/GitHub client secret, guest Turnstile secret, auth hook
# signing secret and MFA key.
AUTH_PERMISSIONS=$(printf '%s' "$AUTH_PERMISSIONS" | jq -c '. + ["vault:read:projects/*/auth/providers/*", "vault:read:projects/*/auth/captcha", "vault:read:projects/*/auth/hooks", "vault:read:projects/*/auth/mfa"]')
GRAPHQL_PERMISSIONS='["vault:read:projects/*/credentials/excalibase_app","projects:info:read","policies:read"]'
# The S3 gateway's one capability (EXC-630); its token exists only where the S3 endpoint is set up (S3_PUBLIC_URL, written by init.sh --s3).
S3GATEWAY_PERMISSIONS='["s3gateway:serve"]'

# Each token is read by one container only, so it is 0600 and owned by that
# container's user: auth runs as distroless nonroot (65532), graphql as uid
# 1000, the S3 gateway as 65531, a uid no other service runs as (it is internet-facing, so it must not be
# able to read auth's token). The directory stays 0755 so each can reach its own file.
AUTH_TOKEN_UID="${AUTH_TOKEN_UID:-65532}"
GRAPHQL_TOKEN_UID="${GRAPHQL_TOKEN_UID:-1000}"
S3GATEWAY_TOKEN_UID="${S3GATEWAY_TOKEN_UID:-65531}"
mkdir -p "$SECRETS_DIR" "$S3GATEWAY_SECRETS_DIR"
chmod 0755 "$SECRETS_DIR" "$S3GATEWAY_SECRETS_DIR"

# Every call has a time limit: a server that takes the connection and never
# answers must not hold the install for ever. The status checks ask for less.
curl() { command curl --connect-timeout 5 --max-time 120 "$@"; }

# A first start on a slow machine takes minutes: provisioning creates its
# database schema before it listens. Waited for 15 minutes by the clock.
echo "[1/5] waiting for provisioning at $PROV_URL ..."
started=$(date +%s)
told=0
until curl -sf --max-time 5 "$PROV_URL/healthz" >/dev/null 2>&1; do
  waited=$(($(date +%s) - started))
  if [ "$waited" -ge 900 ]; then
    echo "ERROR: provisioning did not answer at $PROV_URL/healthz after 15 minutes." >&2
    echo "       See why with 'docker compose logs provisioning' (or 'podman compose ...')," >&2
    echo "       then run 'docker compose up -d' again." >&2
    exit 1
  fi
  if [ $((waited - told)) -ge 30 ]; then
    told=$waited
    echo "  still waiting for provisioning, ${waited}s so far; a first start can take several minutes"
  fi
  sleep 2
done
echo "  provisioning up"

# token_valid <file> — a capability token may always call /api/auth/me, so this
# check works for every token shape without widening any permission list.
token_valid() {
  [ -s "$1" ] || return 1
  curl -fsS "$PROV_URL/api/auth/me" -H "Authorization: Bearer $(cat "$1")" >/dev/null 2>&1
}

# permissions_recorded <token-file> <permissions-json> — true when the list
# recorded beside the token is the one this version asks for, in any order.
permissions_recorded() {
  [ -s "$1$PERMISSIONS_SUFFIX" ] &&
    jq -e --argjson want "$2" 'sort == ($want | sort)' "$1$PERMISSIONS_SUFFIX" >/dev/null 2>&1
}

# restrict_token <token-file> <uid> — readable by that container's user only;
# also tightens a token an older version left 0644.
restrict_token() {
  chown "$2:$2" "$1"
  chmod 0600 "$1"
}

# record_permissions <token-file> <permissions-json>
record_permissions() {
  ( umask 022; printf '%s' "$2" | jq -c 'sort' > "$1$PERMISSIONS_SUFFIX" )
  chmod 0644 "$1$PERMISSIONS_SUFFIX"
}

# Whether the vault holds the signing key it made when it was initialized.
signing_key_present() {
  [ -n "$(curl -sS "$PROV_URL/api/vault/pki/public-key" 2>/dev/null | jq -r '.key // empty')" ]
}

# Where to sign in next, and what the first sign-in asks for.
next_steps() {
  [ -n "${STUDIO_URL:-}" ] || return 0
  echo "Sign in to Studio at $STUDIO_URL"
  [ "${STUDIO_STAFF_REQUIRE_TWO_STEP:-true}" = false ] ||
    echo "At the first sign-in the admin sets up two-step sign-in (an authenticator app)."
}

finish() {
  echo "BOOTSTRAP COMPLETE"
  next_steps
  exit 0
}

# vault_state: open, sealed or uninitialized. A provisioning that does not
# answer yet is retried; one that never answers stops bootstrap rather than
# being taken for a waiting vault.
vault_state() {
  for _ in $(seq 1 60); do
    state=$(curl -fsS --max-time 5 "$PROV_URL/api/vault/status" 2>/dev/null |
      jq -r 'if (.initialized|not) then "uninitialized" elif .sealed then "sealed" else "open" end' 2>/dev/null) || state=
    case "$state" in open | sealed | uninitialized) echo "$state"; return 0 ;; esac
    sleep 2
  done
  echo "ERROR: provisioning did not report the vault state at $PROV_URL/api/vault/status" >&2
  return 1
}
waiting_for_admin() {
  if [ "$1" = uninitialized ]; then
    echo "  the vault is uninitialized: initialize it as the platform admin, as the self-hosting guide"
    echo "  shows under 'Manual vault unseal'. The unseal key is never stored on this host."
  else
    echo "  the vault is sealed: sign in to Studio (/setup) as the platform admin to unseal it, or run"
    echo "  'excalibase-provisioning vault unseal' in the provisioning container."
  fi
}

# s3gateway_settled — true when the gateway's token is not wanted and none is stored
# (no S3_PUBLIC_URL), or is stored, valid and minted with this version's list.
s3gateway_settled() {
  if [ "${S3_PUBLIC_URL:-}" = "" ]; then
    [ ! -e "$S3GATEWAY_TOKEN_FILE" ]
    return
  fi
  { token_valid "$S3GATEWAY_TOKEN_FILE" && permissions_recorded "$S3GATEWAY_TOKEN_FILE" "$S3GATEWAY_PERMISSIONS"; }
}

echo "[2/5] checking the stored service tokens ..."
if token_valid "$AUTH_TOKEN_FILE" && token_valid "$GRAPHQL_TOKEN_FILE" && s3gateway_settled &&
  permissions_recorded "$AUTH_TOKEN_FILE" "$AUTH_PERMISSIONS" &&
  permissions_recorded "$GRAPHQL_TOKEN_FILE" "$GRAPHQL_PERMISSIONS"; then
  echo "  every service token is valid"
  restrict_token "$AUTH_TOKEN_FILE" "$AUTH_TOKEN_UID"
  restrict_token "$GRAPHQL_TOKEN_FILE" "$GRAPHQL_TOKEN_UID"
  [ "${S3_PUBLIC_URL:-}" = "" ] || restrict_token "$S3GATEWAY_TOKEN_FILE" "$S3GATEWAY_TOKEN_UID"
  VAULT=$(vault_state) || exit 1
  if [ "$VAULT" != open ]; then
    waiting_for_admin "$VAULT"
  elif ! signing_key_present; then
    echo "ERROR: the vault is open but holds no signing key; see 'docker compose logs provisioning'" >&2
    exit 1
  fi
  finish
fi

echo "[3/5] platform admin ..."
# true or false. A call that fails is asked again: read as "no admin", it would register one over an install.
has_admin() {
  for _ in 1 2 3 4 5; do
    answer=$(curl -fsS --max-time 10 "$PROV_URL/api/auth/setup-status" 2>/dev/null | jq -r '.hasAdmin' 2>/dev/null) || answer=
    case "$answer" in true | false) echo "$answer"; return 0 ;; esac
    sleep 2
  done
  echo "ERROR: could not ask provisioning whether an admin exists ($PROV_URL/api/auth/setup-status)" >&2
  return 1
}

print_admin() {
  echo "admin credentials (logged here only, not written to any file):"
  echo "  email:    $ADMIN_EMAIL"
  echo "  username: $ADMIN_USERNAME"
  [ -z "$GENERATED_PASSWORD" ] || echo "  password: $GENERATED_PASSWORD"
  [ -z "$GENERATED_PASSWORD" ] || echo "  (save it now: it is not stored anywhere)"
}

signs_in() {
  [ "$(curl -s -o /dev/null -w '%{http_code}' -X POST "$PROV_URL/api/auth/login" -H 'Content-Type: application/json' \
    -d "{\"username\":\"$ADMIN_USERNAME\",\"password\":\"$ADMIN_PASSWORD\"}")" = 200 ]
}

register_admin() {
  GENERATED_PASSWORD=
  if [ -z "${ADMIN_PASSWORD:-}" ]; then
    # Prefix satisfies the complexity rule (upper+lower+digit); hex supplies entropy.
    GENERATED_PASSWORD="Aa1$(head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n')"
    ADMIN_PASSWORD=$GENERATED_PASSWORD
  fi
  # EXC-451: provisioning only promotes this registration to platform_admin
  # when it presents the one-time setup token — provisioning was started with
  # the same SETUP_TOKEN value (compose.yaml requires both share it).
  [ -n "${SETUP_TOKEN:-}" ] || { echo "ERROR: SETUP_TOKEN is empty — cannot register the initial platform admin" >&2; exit 1; }
  REG=$(curl -sS -X POST "$PROV_URL/api/auth/register" -H 'Content-Type: application/json' \
    -d "{\"username\":\"$ADMIN_USERNAME\",\"email\":\"$ADMIN_EMAIL\",\"password\":\"$ADMIN_PASSWORD\",\"setupToken\":\"$SETUP_TOKEN\"}") || REG=
  # The password is shown only for an account it opens: the registration answered with it, or, when the
  # answer was lost on the way, a sign-in with it is accepted.
  if printf '%s' "$REG" | jq -e '.user' >/dev/null 2>&1 || signs_in; then
    echo "  registered $ADMIN_EMAIL"
    print_admin
  else
    echo "ERROR: the platform admin was not created: $(printf '%s' "$REG" | jq -r '.error // empty' 2>/dev/null)" >&2
    exit 1
  fi
}

ADMIN_EXISTS=$(has_admin) || exit 1
if [ "$ADMIN_EXISTS" = true ]; then
  echo "  admin already exists — left as it is"
else
  register_admin
fi

# The installer's own token. A wrong one must not break an install whose service
# tokens work: it says what to run and leaves them as they are.
BOOTSTRAP_TOKEN=$(cat "$BOOTSTRAP_TOKEN_FILE" 2>/dev/null) || BOOTSTRAP_TOKEN=
if [ -z "$BOOTSTRAP_TOKEN" ] || ! token_valid "$BOOTSTRAP_TOKEN_FILE"; then
  if token_valid "$AUTH_TOKEN_FILE" && token_valid "$GRAPHQL_TOKEN_FILE"; then
    echo "WARN: provisioning does not accept the installer's token, so the service tokens were not checked: $REFRESH."
    finish
  fi
  echo "ERROR: provisioning does not accept the installer's token: $REFRESH." >&2
  exit 1
fi

# SERVICE_PRINCIPAL_ABSENT is what service_tokens returns for a principal that
# does not exist yet: the first state of every install, not a failure.
SERVICE_PRINCIPAL_ABSENT=2

# service_tokens <principal> — prints the principal's token listing (metadata
# only, never a secret). curl runs without -f so a 404 is told apart from a
# transport failure, and a non-200 body is never read as a listing.
service_tokens() {
  BODY=/tmp/service-tokens.json
  CODE=$(curl -sS -o "$BODY" -w '%{http_code}' \
    "$PROV_URL/api/admin/service-accounts/$1/tokens" \
    -H "Authorization: Bearer $BOOTSTRAP_TOKEN") || return 1
  case "$CODE" in
    200) cat "$BODY" ;;
    404) return $SERVICE_PRINCIPAL_ABSENT ;;
    *)   return 1 ;;
  esac
}

# permissions_current <principal> <permissions-json> — true when the principal
# owns at least one token and every one carries exactly this list. Called
# directly, never as $(...), so its exit really ends the script.
permissions_current() {
  LISTING=$(service_tokens "$1")
  case $? in
    0) ;;
    "$SERVICE_PRINCIPAL_ABSENT") return 1 ;;
    *) echo "ERROR: reading the $1 token listing failed" >&2; exit 1 ;;
  esac
  printf '%s' "$LISTING" | jq -e --argjson want "$2" \
    'length > 0 and all(.[]; ((.permissions // []) | sort) == ($want | sort))' >/dev/null
}

# revoke_service_tokens <principal> — retires every token it owns, so a
# re-mint never leaves the old permission list in circulation.
revoke_service_tokens() {
  LISTING=$(service_tokens "$1")
  case $? in
    0) ;;
    "$SERVICE_PRINCIPAL_ABSENT") return 0 ;;
    *) return 1 ;;
  esac
  for HASH in $(printf '%s' "$LISTING" | jq -r '.[].tokenHash'); do
    curl -fsS -X DELETE "$PROV_URL/api/auth/tokens/$HASH" \
      -H "Authorization: Bearer $BOOTSTRAP_TOKEN" >/dev/null || return 1
  done
}

# mint_service_token <name> <permissions-json> <file> — creates the principal if
# absent (the endpoint is idempotent by name) and writes its token to the file.
# The secret is never echoed to the log.
mint_service_token() {
  ID=$(curl -fsS -X POST "$PROV_URL/api/admin/service-accounts" \
    -H "Authorization: Bearer $BOOTSTRAP_TOKEN" -H 'Content-Type: application/json' \
    -d "{\"name\":\"$1\"}" | jq -r '.id')
  if [ -z "$ID" ] || [ "$ID" = "null" ]; then
    echo "ERROR: could not create the $1 service account"; exit 1
  fi
  TOKEN=$(curl -fsS -X POST "$PROV_URL/api/auth/tokens" \
    -H "Authorization: Bearer $BOOTSTRAP_TOKEN" -H 'Content-Type: application/json' \
    -d "{\"name\":\"$1\",\"expiresIn\":\"never\",\"userId\":\"$ID\",\"permissions\":$2}" \
    | jq -r '.token')
  if [ -z "$TOKEN" ] || [ "$TOKEN" = "null" ]; then
    echo "ERROR: could not mint the $1 token"; exit 1
  fi
  # No trailing newline — the consumers trim, but keep the file clean.
  ( umask 077; printf '%s' "$TOKEN" > "$3" )
  echo "  minted $1"
}

# ensure_service_token <name> <permissions-json> <file> <reader-uid> — keeps a
# stored token that authenticates and carries exactly this list; otherwise
# revokes every token the principal owns and mints one.
ensure_service_token() {
  if token_valid "$3" && permissions_current "$1" "$2"; then
    echo "  $1 token is valid"
  else
    revoke_service_tokens "$1" || { echo "ERROR: could not revoke the stored $1 tokens"; exit 1; }
    mint_service_token "$1" "$2" "$3"
  fi
  restrict_token "$3" "$4"
  record_permissions "$3" "$2"
}

echo "[4/5] service identities ..."
ensure_service_token svc-auth "$AUTH_PERMISSIONS" "$AUTH_TOKEN_FILE" "$AUTH_TOKEN_UID"
ensure_service_token svc-graphql "$GRAPHQL_PERMISSIONS" "$GRAPHQL_TOKEN_FILE" "$GRAPHQL_TOKEN_UID"
if [ "${S3_PUBLIC_URL:-}" != "" ]; then
  ensure_service_token svc-s3gateway "$S3GATEWAY_PERMISSIONS" "$S3GATEWAY_TOKEN_FILE" "$S3GATEWAY_TOKEN_UID"
else
  # The endpoint is off: no token of the gateway's stays honoured.
  revoke_service_tokens svc-s3gateway || { echo "ERROR: could not revoke the stored svc-s3gateway tokens"; exit 1; }
  rm -f "$S3GATEWAY_TOKEN_FILE" "$S3GATEWAY_TOKEN_FILE$PERMISSIONS_SUFFIX"
fi

echo "[5/5] signing key ..."
VAULT=$(vault_state) || exit 1
if [ "$VAULT" != open ]; then
  waiting_for_admin "$VAULT"
elif signing_key_present; then
  echo "  present"
else
  echo "ERROR: the vault is open but holds no signing key; see 'docker compose logs provisioning'" >&2
  exit 1
fi

finish
