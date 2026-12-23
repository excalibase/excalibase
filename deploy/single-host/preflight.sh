#!/bin/sh
# Refuses to start the stack on a known, weak or reused secret, or with auth
# hooks able to reach the host itself. Runs before
# Postgres initialises, so a bad .env never becomes a database password.
# init.sh generates values that pass.
# The app registry overlay needs Compose 2.20 or newer; an older one refuses the file before this runs.
set -eu

weak="password password123 changeme secret admin postgres hana001 example test"
problems=0

complain() {
  echo "preflight: $*" >&2
  problems=$((problems + 1))
}

is_weak() {
  for known in $weak; do
    [ "$1" = "$known" ] && return 0
  done
  return 1
}

# A generated secret: at least 32 hex characters, more than one distinct.
check_secret() {
  name=$1
  value=$2
  if [ -z "$value" ]; then
    complain "$name is empty; run ./init.sh"
  elif is_weak "$value"; then
    complain "$name is a known default; run ./init.sh"
  elif ! printf '%s' "$value" | grep -Eq '^[0-9a-f]{32,}$'; then
    complain "$name must be at least 32 hex characters (openssl rand -hex 32)"
  elif [ "$(printf '%s' "$value" | fold -w1 | sort -u | wc -l)" -lt 8 ]; then
    complain "$name is not random"
  fi
}

check_secret POSTGRES_PASSWORD "${POSTGRES_PASSWORD:-}"
check_secret SETUP_TOKEN "${SETUP_TOKEN:-}"
check_secret OBJECTSTORE_ROOT_SECRET "${OBJECTSTORE_ROOT_SECRET:-}"
check_secret OBJECTSTORE_BACKUPS_SECRET "${OBJECTSTORE_BACKUPS_SECRET:-}"
check_secret OBJECTSTORE_FILES_SECRET "${OBJECTSTORE_FILES_SECRET:-}"
distinct=$(printf '%s\n' "${POSTGRES_PASSWORD:-}" "${SETUP_TOKEN:-}" "${OBJECTSTORE_ROOT_SECRET:-}" \
  "${OBJECTSTORE_BACKUPS_SECRET:-}" "${OBJECTSTORE_FILES_SECRET:-}" | sort -u | wc -l)
if [ "$distinct" -ne 5 ]; then
  complain "every secret in .env must differ from the others"
fi

# Auth hooks (EXC-662): the host's own public address passes the built-in check,
# so hooks are offered only with it refused, as the Helm chart requires. Hooks follow the
# setting: no AUTH_HOOKS_DENY_CIDRS, no hooks; a list that is set must be valid.
# Read as the chart's platform-aio.denyCIDRs does: comma-separated, blanks
# skipped, every entry a CIDR, at least one entry.
if [ -n "${AUTH_HOOKS_DENY_CIDRS:-}" ]; then
  ipv4='^((25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])[.]){3}(25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])/([1-9]|[12][0-9]|3[0-2])$'
  ipv6='^[0-9a-fA-F:]*:[0-9a-fA-F:]*/([1-9]|[1-9][0-9]|1[01][0-9]|12[0-8])$'
  entries=$(printf '%s' "${AUTH_HOOKS_DENY_CIDRS:-}" | tr ',' '\n' | sed 's/^[[:space:]]*//; s/[[:space:]]*$//' | grep -v '^$' || true)
  invalid=$(printf '%s\n' "$entries" | grep -v '^$' | grep -Ev "$ipv4" | grep -Ev "$ipv6" || true)
  if [ -z "$entries" ]; then
    complain "AUTH_HOOKS_DENY_CIDRS is set but names no address: the host's own public addresses, comma-separated (init.sh --auth-hooks fills it)"
  elif [ -n "$invalid" ]; then
    complain "AUTH_HOOKS_DENY_CIDRS must be comma-separated CIDRs such as 203.0.113.7/32,2001:db8::7/128; not a CIDR: $(printf '%s' "$invalid" | tr '\n' ' ')"
  fi
fi

# Git builds run untrusted code (EXC-547): the chart requires their list and so
# does this. IPv4 only, as the builds' policy has no IPv6 rule to deny from.
if [ "${SITES_GIT_BUILDS_ENABLED:-}" = true ]; then
  ipv4='^((25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])[.]){3}(25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])/([1-9]|[12][0-9]|3[0-2])$'
  entries=$(printf '%s' "${BUILD_EGRESS_EXTRA_DENY_CIDRS:-}" | tr ',' '\n' | sed 's/^[[:space:]]*//; s/[[:space:]]*$//' | grep -v '^$' || true)
  invalid=$(printf '%s\n' "$entries" | grep -v '^$' | grep -Ev "$ipv4" || true)
  if [ -z "$entries" ]; then
    complain "SITES_GIT_BUILDS_ENABLED needs BUILD_EGRESS_EXTRA_DENY_CIDRS: the host's own public addresses, comma-separated; APP_EGRESS_EXTRA_DENY_CIDRS does not apply to builds"
  elif [ -n "$invalid" ]; then
    complain "BUILD_EGRESS_EXTRA_DENY_CIDRS must be comma-separated IPv4 CIDRs such as 203.0.113.7/32; refused: $(printf '%s' "$invalid" | tr '\n' ' ')"
  fi
fi

# Log drains (EXC-658): the forwarder's token unlocks every drain's key.
if [ -n "${LOG_FORWARDER_TOKEN:-}" ]; then
  check_secret LOG_FORWARDER_TOKEN "${LOG_FORWARDER_TOKEN:-}"
  for other in "${POSTGRES_PASSWORD:-}" "${SETUP_TOKEN:-}" "${OBJECTSTORE_ROOT_SECRET:-}" \
    "${OBJECTSTORE_BACKUPS_SECRET:-}" "${OBJECTSTORE_FILES_SECRET:-}"; do
    if [ "${LOG_FORWARDER_TOKEN:-}" = "$other" ]; then
      complain "LOG_FORWARDER_TOKEN must differ from the other secrets"
    fi
  done
fi

# Stored logs, search and drains read Loki at HOST_LOGS_LOKI_URL, which compose no longer
# fills in (EXC-902): an .env with a log profile and no URL would ship and drain nothing, silently.
case ",${COMPOSE_PROFILES:-}," in
  *,hostlogs,* | *,hostlogs-s3,* | *,logdrains,*)
    [ -n "${HOST_LOGS_LOKI_URL:-}" ] || complain "HOST_LOGS_LOKI_URL is empty but a log profile is on: add HOST_LOGS_LOKI_URL=http://loki:3100 to .env, or re-run ./init.sh --host-logs"
    ;;
esac

# Stored logs in object storage (EXC-905): a bucket of their own, a day the s3 period
# starts, and a key that is none of the tenants' (backups, files, the bundled store).
case ",${COMPOSE_PROFILES:-}," in
  *,hostlogs-s3,*)
    for name in LOG_S3_ENDPOINT LOG_S3_BUCKET LOG_S3_REGION LOG_S3_FROM LOG_S3_ACCESS_KEY_ID LOG_S3_SECRET_ACCESS_KEY; do
      eval "value=\${$name:-}"
      [ -n "$value" ] || complain "$name is empty: --host-logs-s3 needs it in .env (docs: OPERATOR.md, Loki object storage)"
    done
    if [ -n "${LOG_S3_ENDPOINT:-}" ] && ! printf '%s' "$LOG_S3_ENDPOINT" | grep -Eq '^https?://[A-Za-z0-9.-]+(:[0-9]+)?$'; then
      complain "LOG_S3_ENDPOINT must be http(s)://host[:port] with no path"
    fi
    # The firewall lets the bucket's way out reach public addresses only: refuse what it would drop.
    endpoint_host=${LOG_S3_ENDPOINT#*://}; endpoint_host=${endpoint_host%%:*}; endpoint_host=${endpoint_host%%/*}
    endpoint_host=$(printf '%s' "$endpoint_host" | tr 'A-Z' 'a-z')
    # A last label that is a number is read as an IPv4 address (octal, hex, a single integer, short forms): only
    # plain dotted decimal passes, so a private address cannot hide in another spelling.
    last_label=${endpoint_host##*.}
    if printf '%s' "$last_label" | grep -Eq '^(0x[0-9a-f]*|[0-9]+)$' \
      && ! printf '%s' "$endpoint_host" | grep -Eq '^((25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])[.]){3}(25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])$'; then
      complain "LOG_S3_ENDPOINT $endpoint_host is not a plain dotted-decimal address (octal, hex and short forms hide private addresses)"
    fi
    case $endpoint_host in
      "") ;;
      0.* | 10.* | 127.* | 169.254.* | 192.168.* | 100.6[4-9].* | 100.[7-9][0-9].* | 100.1[01][0-9].* | 100.12[0-7].* | 172.1[6-9].* | 172.2[0-9].* | 172.3[01].* | 192.0.0.* | 22[4-9].* | 2[3-5][0-9].*)
        complain "LOG_S3_ENDPOINT $endpoint_host is a private, loopback or link-local address: the way out reaches public addresses only" ;;
      *.local | *.internal | *.lan | *.localdomain | *.svc | *.home.arpa | localhost)
        complain "LOG_S3_ENDPOINT $endpoint_host is a local name: the way out reaches public addresses only" ;;
      *.*) ;;
      *) complain "LOG_S3_ENDPOINT $endpoint_host has no dot, so it is a local name: the way out reaches public addresses only" ;;
    esac
    if [ -n "${LOG_S3_FROM:-}" ]; then
      # A real date (date -d refuses 2027-13-45) written YYYY-MM-DD, after the first period.
      if ! printf '%s' "$LOG_S3_FROM" | grep -Eq '^[0-9]{4}-[0-9]{2}-[0-9]{2}$' \
        || [ "$(date -u -d "$LOG_S3_FROM" +%F 2>/dev/null || true)" != "$LOG_S3_FROM" ] \
        || [ "$LOG_S3_FROM" \< 2024-01-02 ]; then
        complain "LOG_S3_FROM must be a real date such as 2027-01-15, after 2024-01-01"
      fi
    fi
    if [ -n "${LOG_S3_FALLBACK_FROM:-}" ]; then
      if ! printf '%s' "$LOG_S3_FALLBACK_FROM" | grep -Eq '^[0-9]{4}-[0-9]{2}-[0-9]{2}$' \
        || [ "$(date -u -d "$LOG_S3_FALLBACK_FROM" +%F 2>/dev/null || true)" != "$LOG_S3_FALLBACK_FROM" ] \
        || [ "$LOG_S3_FALLBACK_FROM" \< "${LOG_S3_FROM:-9999}" ] || [ "$LOG_S3_FALLBACK_FROM" = "${LOG_S3_FROM:-}" ]; then
        complain "LOG_S3_FALLBACK_FROM must be a real date after LOG_S3_FROM"
      fi
    fi
    for tenant in "${POSTGRES_PASSWORD:-}" "${SETUP_TOKEN:-}" "${OBJECTSTORE_ROOT_SECRET:-}" "${OBJECTSTORE_BACKUPS_SECRET:-}" \
      "${OBJECTSTORE_FILES_SECRET:-}" "${BACKUP_DEFAULT_SECRET_ACCESS_KEY:-}" "${STORAGE_SECRET_ACCESS_KEY:-}"; do
      if [ -n "$tenant" ] && [ "${LOG_S3_SECRET_ACCESS_KEY:-}" = "$tenant" ]; then
        complain "LOG_S3_SECRET_ACCESS_KEY is another secret of this install (backups, files or the bundled store); logs need a key of their own"
      fi
    done
    case "${LOG_S3_ACCESS_KEY_ID:-}" in
      "${BACKUP_DEFAULT_ACCESS_KEY_ID:-excalibase-backups}" | "${STORAGE_ACCESS_KEY_ID:-excalibase-files}" | excalibase-backups | excalibase-files)
        complain "LOG_S3_ACCESS_KEY_ID is a tenant key id (backups or files); logs need a key of their own" ;;
    esac
    ;;
esac

# Host firewall (EXC-683). On Docker the platform's bridges reach the host and
# the tenants' bridge the LAN unless it runs; it is on unless HOST_FIREWALL=off,
# and provisioning and the edge wait for it healthy. Here, on every up, an
# install missing what it needs is told so, rather than left waiting on it.
# Rootless Podman (uid 0, which init.sh writes for it alone) is exempt: its
# bridges live in the user's own namespace and its engine has no DOCKER-USER chain.
if [ "${ENGINE_SOCKET_UID:-1000}" != 0 ]; then
  case "${HOST_FIREWALL:-}" in
    off) firewall= ;;
    "") firewall=on ;;
    *) firewall=; complain "HOST_FIREWALL must be off or unset, not ${HOST_FIREWALL}" ;;
  esac
  if [ -n "$firewall" ]; then
    # The firewall runs the platform image, and 1.6.2 and before lack iptables and the
    # proxy's bridges file. Fail closed: only a plain release after 1.6.2, a trunk
    # build or CI's own; floating tags (1.6, 1, latest) name 1.6.2 today.
    tag=${PLATFORM_TAG:-}
    case $tag in
      ci) ;;
      main-*) printf '%s' "${tag#main-}" | grep -Eq '^[0-9a-f]{7,40}$' || tag_refused=1 ;;
      *)
        if printf '%s' "$tag" | grep -Eq '^[0-9]+[.][0-9]+[.][0-9]+$'; then
          [ "$(printf '%s\n%s\n' "$tag" 1.6.2 | sort -t. -k1,1n -k2,2n -k3,3n | tail -1)" != 1.6.2 ] || tag_refused=1
        else
          tag_refused=1
        fi
        ;;
    esac
    [ -z "${tag_refused:-}" ] || complain "TAG '${tag}' does not run the host firewall: set TAG in .env to a trunk build (main-<sha>) until a release after 1.6.2 exists, or HOST_FIREWALL=off"
    # The firewall would refuse these words at the rule; say so before anything starts.
    octet='(25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])'
    denied=$(printf '%s' "${APP_EGRESS_EXTRA_DENY_CIDRS:-}" | tr ',' '\n' | sed 's/^[[:space:]]*//; s/[[:space:]]*$//' | grep -v '^$' \
      | grep -Ev "^($octet[.]){3}$octet/([0-9]|[12][0-9]|3[0-2])\$" || true)
    [ -z "$denied" ] || complain "APP_EGRESS_EXTRA_DENY_CIDRS must be comma-separated IPv4 CIDRs, as provisioning reads it; not one: $(printf '%s' "$denied" | tr '\n' ' ')"
    [ -n "${HOST_RESOLV_CONF:-}" ] || complain "HOST_RESOLV_CONF is unset: the resolv.conf Docker forwards lookups to (/run/systemd/resolve/resolv.conf when /etc/resolv.conf names only 127.0.0.53, else /etc/resolv.conf)"
  fi
fi

# Rootless Podman's egress leaves as this user's own connections, which nothing here can
# guard (EXC-687): it takes a yes, here before provisioning fails on it.
if [ "${ENGINE_SOCKET_UID:-1000}" = 0 ] && [ "${APP_HOSTING_ENABLED:-false}" = true ] && [ "${APP_EGRESS:-none}" = internet ] && [ "${APP_EGRESS_UNGUARDED:-}" != accept ]; then
  complain "APP_EGRESS=internet on rootless Podman reaches the LAN and cloud metadata, unguarded: keep APP_EGRESS=none, use Docker, or set APP_EGRESS_UNGUARDED=accept"
fi

# Optional: unset means bootstrap generates one and prints it once.
admin=${ADMIN_PASSWORD:-}
if [ -n "$admin" ] && { is_weak "$admin" || [ "${#admin}" -lt 12 ]; }; then
  complain "ADMIN_PASSWORD is weak; use 12+ characters or leave it unset to have one generated"
fi

if [ "$problems" -gt 0 ]; then
  exit 1
fi
echo "preflight: ok"
