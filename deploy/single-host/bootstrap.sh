#!/bin/sh
# Docker/Podman AIO bootstrap — mirrors the k8s platform-bootstrap Job.
#
# Flow (idempotent, each step checks state and skips if already done):
#   1. wait for provisioning /healthz
#   2. if both service tokens on disk still authenticate and were minted with
#      this version's permission lists, there is nothing to do
#   3. otherwise register (first run) or reuse the platform admin and log in for
#      a 12h session — the session is never written anywhere
#   4. ensure the svc-auth and svc-graphql service principals (and svc-s3gateway while
#      S3_PUBLIC_URL is set) exist and mint one
#      non-expiring capability token each, written to $SECRETS_DIR; a token whose
#      permission list differs from the one below is revoked and re-minted
#   5. seed the ES256 signing keypair into vault (bbolt auto-init/unseal in
#      selfhosted/docker — no /api/vault/init or /unseal needed). Under manual
#      unseal (EXC-579) the vault waits for the admin: this step is skipped and
#      the admin initializes or unseals it in Studio, which seeds the key.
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

# Permission lists — keep in sync with charts/platform-aio values.yaml.
AUTH_PERMISSIONS='["vault:read:pki/signing/*","vault:read:projects/*/credentials/auth_admin","projects:info:read","email:send"]'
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

# Returns the first bytes of the vault signing key (empty when absent).
signing_key_present() {
  curl -sS "$PROV_URL/api/vault/secrets/pki/signing/private" \
    -H "Authorization: Bearer $1" 2>/dev/null | jq -r '.key // empty' | head -c 10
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
  echo "  the vault is $1: sign in to Studio (/setup) as the platform admin to"
  echo "  initialize or unseal it, or run 'excalibase-provisioning vault unseal' in the"
  echo "  provisioning container. The unseal key is never stored on this host."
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
if token_valid "$AUTH_TOKEN_FILE" && token_valid "$GRAPHQL_TOKEN_FILE" && s3gateway_settled; then
  echo "  every service token is valid"
  restrict_token "$AUTH_TOKEN_FILE" "$AUTH_TOKEN_UID"
  restrict_token "$GRAPHQL_TOKEN_FILE" "$GRAPHQL_TOKEN_UID"
  [ "${S3_PUBLIC_URL:-}" = "" ] || restrict_token "$S3GATEWAY_TOKEN_FILE" "$S3GATEWAY_TOKEN_UID"
  VAULT=$(vault_state) || exit 1
  KEY_SETTLED=0
  if [ "$VAULT" != open ] || [ -n "$(signing_key_present "$(cat "$AUTH_TOKEN_FILE")")" ]; then
    KEY_SETTLED=1
  fi
  if permissions_recorded "$AUTH_TOKEN_FILE" "$AUTH_PERMISSIONS" &&
    permissions_recorded "$GRAPHQL_TOKEN_FILE" "$GRAPHQL_PERMISSIONS"; then
    if [ "$VAULT" != open ]; then
      waiting_for_admin "$VAULT"
      echo "BOOTSTRAP COMPLETE"
      exit 0
    fi
    if [ "$KEY_SETTLED" = 1 ]; then
      echo "  signing key present — nothing to do"
      echo "BOOTSTRAP COMPLETE"
      exit 0
    fi
    echo "  signing key missing — an admin session is needed to seed it"
  elif [ "$KEY_SETTLED" = 1 ] && [ -z "${ADMIN_PASSWORD:-}" ]; then
    # The admin's password is stored nowhere, so a doomed login (which counts
    # toward the admin's lockout) is not attempted; the old tokens keep working.
    echo "WARN: the service tokens may carry another permission list than this version"
    echo "      declares. Set ADMIN_PASSWORD (the platform admin's password) and run the"
    echo "      bootstrap service again to re-mint them."
    [ "$VAULT" = open ] || waiting_for_admin "$VAULT"
    echo "BOOTSTRAP COMPLETE"
    exit 0
  else
    echo "  their permission lists may differ from this version's — re-minting needs an admin session"
  fi
elif token_valid "$AUTH_TOKEN_FILE" && token_valid "$GRAPHQL_TOKEN_FILE" && [ -z "${ADMIN_PASSWORD:-}" ]; then
  # Only the gateway's token is off (minted for a flag just turned on, or left
  # over from one turned off). Auth and graphql keep working; a login that is
  # bound to fail is not attempted because it counts toward the admin's lockout.
  restrict_token "$AUTH_TOKEN_FILE" "$AUTH_TOKEN_UID"
  restrict_token "$GRAPHQL_TOKEN_FILE" "$GRAPHQL_TOKEN_UID"
  echo "WARN: the S3 gateway's token needs an admin session: to mint it after the S3 endpoint"
  echo "      was set up, or to revoke it after it was removed. Set"
  echo "      ADMIN_PASSWORD (the platform admin's password) and run the bootstrap"
  echo "      service again. Auth and graphql are unaffected."
  echo "BOOTSTRAP COMPLETE"
  exit 0
fi

echo "[3/5] platform admin ..."
ADMIN_REGISTERED=0
if [ -z "${ADMIN_PASSWORD:-}" ]; then
  # Prefix satisfies the complexity rule (upper+lower+digit); hex supplies entropy.
  ADMIN_PASSWORD="Aa1$(head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n')"
fi
# EXC-451: provisioning only promotes this registration to platform_admin
# when it presents the one-time setup token — provisioning was started with
# the same SETUP_TOKEN value (compose.yaml requires both share it).
[ -n "${SETUP_TOKEN:-}" ] || { echo "ERROR: SETUP_TOKEN is empty — cannot register the initial platform admin" >&2; exit 1; }
REG=$(curl -sS -X POST "$PROV_URL/api/auth/register" -H "X-Return-Session-Token: true" \
  -H 'Content-Type: application/json' \
  -d "{\"username\":\"$ADMIN_USERNAME\",\"email\":\"$ADMIN_EMAIL\",\"password\":\"$ADMIN_PASSWORD\",\"setupToken\":\"$SETUP_TOKEN\"}")
if echo "$REG" | jq -e '.token // .id // .user' >/dev/null 2>&1; then
  ADMIN_REGISTERED=1
  echo "  registered $ADMIN_EMAIL"
else
  echo "  admin already exists — reusing it"
fi

SESSION=$(curl -sS -X POST "$PROV_URL/api/auth/login" -H "X-Return-Session-Token: true" \
  -H 'Content-Type: application/json' \
  -d "{\"username\":\"$ADMIN_USERNAME\",\"password\":\"$ADMIN_PASSWORD\"}" | jq -r '.token')
if [ -z "$SESSION" ] || [ "$SESSION" = "null" ]; then
  echo "ERROR: admin login failed. The platform admin already exists and its"
  echo "       password is not stored anywhere — re-run with ADMIN_PASSWORD set."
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
    -H "Authorization: Bearer $SESSION") || return 1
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
      -H "Authorization: Bearer $SESSION" >/dev/null || return 1
  done
}

# mint_service_token <name> <permissions-json> <file> — creates the principal if
# absent (the endpoint is idempotent by name) and writes its token to the file.
# The secret is never echoed to the log.
mint_service_token() {
  ID=$(curl -fsS -X POST "$PROV_URL/api/admin/service-accounts" \
    -H "Authorization: Bearer $SESSION" -H 'Content-Type: application/json' \
    -d "{\"name\":\"$1\"}" | jq -r '.id')
  if [ -z "$ID" ] || [ "$ID" = "null" ]; then
    echo "ERROR: could not create the $1 service account"; exit 1
  fi
  TOKEN=$(curl -fsS -X POST "$PROV_URL/api/auth/tokens" \
    -H "Authorization: Bearer $SESSION" -H 'Content-Type: application/json' \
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
elif [ -z "$(signing_key_present "$SESSION")" ]; then
  openssl ecparam -name prime256v1 -genkey -noout -out /tmp/priv.pem
  openssl ec -in /tmp/priv.pem -pubout -out /tmp/pub.pem 2>/dev/null
  PRIV=$(jq -Rs . < /tmp/priv.pem)
  PUB=$(jq -Rs . < /tmp/pub.pem)
  curl -sS -X PUT "$PROV_URL/api/vault/secrets/pki/signing/private" \
    -H "Authorization: Bearer $SESSION" -H 'Content-Type: application/json' \
    -d "{\"key\":$PRIV}" >/dev/null
  curl -sS -X PUT "$PROV_URL/api/vault/secrets/pki/signing/public" \
    -H "Authorization: Bearer $SESSION" -H 'Content-Type: application/json' \
    -d "{\"key\":$PUB}" >/dev/null
  echo "  seeded ES256 signing keypair"
else
  echo "  already present"
fi

if [ "$ADMIN_REGISTERED" = "1" ]; then
  echo "admin credentials (logged here only — not written to any file):"
  echo "  email:    $ADMIN_EMAIL"
  echo "  username: $ADMIN_USERNAME"
  echo "  password: $ADMIN_PASSWORD"
  echo "  (save these now — the password is not persisted anywhere)"
fi

echo "BOOTSTRAP COMPLETE"
