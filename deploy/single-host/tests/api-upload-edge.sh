#!/usr/bin/env sh
# Studio page headers (EXC-809) are checked here too, through the same edge.
# /api upload size (EXC-621): the real Caddyfile in the compose file's Caddy
# image in front of the real Studio nginx.conf, with a stand-in for
# provisioning. Like Kubernetes, /api takes 10 MiB, enforced at the edge; Studio's
# nginx must not be stricter, and the Studio allowlist answers before any body.
#
#   sh deploy/single-host/tests/api-upload-edge.sh [docker|podman]
set -eu

DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
# EXC-881: CI pulls Docker Hub images from its mirror (IMAGE_MIRROR); unset, the names are unchanged.
# shellcheck disable=SC1091
. "$DIR/../../ci/mirror-images.sh"
ENGINE=${1:-docker}
CADDY_IMAGE=$(sed -n 's/^ *image: \(docker.io\/library\/caddy:.*\)$/\1/p' "$DIR/../compose.yaml")
[ -n "$CADDY_IMAGE" ] || { echo "no Caddy image in compose.yaml" >&2; exit 1; }
CADDY_IMAGE=$(mirror_ref "$CADDY_IMAGE")
NGINX_IMAGE=$(sed -n 's/^FROM \(${HUB_MIRROR}\)\{0,1\}\(nginx:.*\)$/\2/p' "$DIR/../../../frontend/Dockerfile")
[ -n "$NGINX_IMAGE" ] || { echo "no nginx image in frontend/Dockerfile" >&2; exit 1; }
NGINX_IMAGE=$(mirror_ref "$NGINX_IMAGE")
NET=api-upload-edge-test-$$
FAILURES=0

cleanup() {
  $ENGINE rm -f "$NET-edge" "$NET-fenced" "$NET-provisioning" "$NET-studio" >/dev/null 2>&1 || true
  $ENGINE network rm "$NET" >/dev/null 2>&1 || true
}
trap cleanup EXIT

$ENGINE network create "$NET" >/dev/null
# Provisioning reads the whole body, as the real one does, and answers 200.
STUB='import http.server
class Stub(http.server.BaseHTTPRequestHandler):
    def do_POST(self):
        self.rfile.read(int(self.headers.get("Content-Length", 0)))
        self.send_response(200); self.end_headers(); self.wfile.write(b"provisioning")
    do_PUT = do_POST
http.server.ThreadingHTTPServer(("", 24006), Stub).serve_forever()'
$ENGINE run -d --name "$NET-provisioning" --network "$NET" --network-alias provisioning \
  "$(mirror_ref docker.io/library/python:3.13-alpine)" python -c "$STUB" >/dev/null
# The real nginx.conf and resolver script, as the Studio image runs them.
# (copied in, not mounted: the entrypoint script edits the file in place)
# STORAGE_PUBLIC_ORIGIN is what compose gives Studio: the platform's own origin, which every file link names.
STORAGE_ORIGIN=https://api.example.test:8443
$ENGINE create --name "$NET-studio" --network "$NET" --network-alias studio -e "STORAGE_PUBLIC_ORIGIN=$STORAGE_ORIGIN" "$NGINX_IMAGE" >/dev/null
$ENGINE cp "$DIR/../../../frontend/nginx.conf" "$NET-studio:/etc/nginx/conf.d/default.conf"
# The Dockerfile marks the resolver script executable; a checkout may not, so do the same on a copy.
STAGE=$(mktemp -d)
for script in 10-resolver.sh 20-storage-origin.sh; do
  cp "$DIR/../../../frontend/docker-entrypoint.d/$script" "$STAGE/" && chmod +x "$STAGE/$script"
  $ENGINE cp "$STAGE/$script" "$NET-studio:/docker-entrypoint.d/$script"
done
rm -rf "$STAGE"
$ENGINE start "$NET-studio" >/dev/null
$ENGINE run -d --name "$NET-edge" --network "$NET" -p 127.0.0.1::443 \
  -e EXCALIBASE_DOMAIN=example.test -e EXCALIBASE_TLS=internal -e STUDIO_ALLOW_CIDRS="0.0.0.0/0 ::/0" \
  -v "$DIR/../edge/Caddyfile:/etc/caddy/Caddyfile:ro" "$CADDY_IMAGE" >/dev/null
# The same edge with a Studio allowlist this client is not on.
$ENGINE run -d --name "$NET-fenced" --network "$NET" -p 127.0.0.1::443 \
  -e EXCALIBASE_DOMAIN=example.test -e EXCALIBASE_TLS=internal -e STUDIO_ALLOW_CIDRS=203.0.113.0/24 \
  -v "$DIR/../edge/Caddyfile:/etc/caddy/Caddyfile:ro" "$CADDY_IMAGE" >/dev/null
PORT=$($ENGINE port "$NET-edge" 443/tcp | head -1 | sed 's/.*://')
FENCED_PORT=$($ENGINE port "$NET-fenced" 443/tcp | head -1 | sed 's/.*://')
sleep 4

# answer <path> <MiB>: the status and body the edge gives a POST of that size.
answer() {
  head -c $(($2 * 1024 * 1024)) /dev/zero | curl -sk --max-time 120 -o - -w ' %{http_code}' \
    --resolve "studio.example.test:$PORT:127.0.0.1" -X POST --data-binary @- \
    -H 'Content-Type: application/octet-stream' "https://studio.example.test:$PORT$1" | tr -d '\n'
}
expect() {
  label=$1 want=$2; shift 2
  got=$(answer "$@")
  case "$got" in
    *"$want") echo "   PASS $label: $got" ;;
    *) echo "   FAIL $label: got '$got', want '$want'"; FAILURES=$((FAILURES + 1)) ;;
  esac
}

UPLOAD=/api/projects/p1/apps/a1/deploy
expect "a 2 MiB upload reaches provisioning" "provisioning 200" $UPLOAD 2
expect "a 9 MiB upload reaches provisioning" "provisioning 200" $UPLOAD 9
expect "an 11 MiB upload is refused" " 413" $UPLOAD 11

# A table import takes a file of 50 MiB and the form around it (EXC-1255).
IMPORT=/api/schema/p1/import
expect "a 12 MiB import reaches provisioning" "provisioning 200" $IMPORT 12
expect "a 12 MiB import preview reaches provisioning" "provisioning 200" $IMPORT/preview 12
expect "a 51 MiB import reaches provisioning" "provisioning 200" $IMPORT 51
expect "a 52 MiB import is refused" " 413" $IMPORT 52
expect "a 52 MiB import preview is refused" " 413" $IMPORT/preview 52
expect "the list of import runs keeps the 10 MiB cap" " 413" $IMPORT/runs 11
expect "another schema route keeps the 10 MiB cap" " 413" /api/schema/p1/query 11

# put <MiB>: the status and body the api host gives a PUT of that size to an upload link (EXC-1076).
put_answer() {
  head -c $(($2 * 1024 * 1024)) /dev/zero | curl -sk --max-time 120 -o - -w ' %{http_code}' \
    --resolve "api.example.test:$PORT:127.0.0.1" -X PUT --data-binary @- \
    -H 'Content-Type: application/octet-stream' "https://api.example.test:$PORT$1" | tr -d '\n'
}
put_expect() {
  label=$1 want=$2; shift 2
  got=$(put_answer "$@")
  case "$got" in
    *"$want") echo "   PASS $label: $got" ;;
    *) echo "   FAIL $label: got '$got', want '$want'"; FAILURES=$((FAILURES + 1)) ;;
  esac
}
LINK=/storage/v1/object/upload/p1/media/upl_1
put_expect "a 60 MiB body reaches an upload link" "provisioning 200" $LINK 60
put_expect "a 65 MiB body is refused at an upload link" " 413" $LINK 65
put_expect "any other path on the api host still takes 10 MiB" " 413" /storage/v1/p1/buckets/media/upload-url 11
put_expect "a 9 MiB body on another api path still passes" "provisioning 200" /storage/v1/p1/buckets/media/upload-url 9

# header <name>: that response header of GET / on Studio, through the edge (EXC-809).
PAGE_HEADERS=$(curl -sk --max-time 30 -D - -o /dev/null --resolve "studio.example.test:$PORT:127.0.0.1" "https://studio.example.test:$PORT/")
has_header() {
  if printf '%s' "$PAGE_HEADERS" | tr -d '\r' | grep -qiF "$1"; then echo "   PASS Studio's page carries $1"
  else echo "   FAIL Studio's page lacks $1"; FAILURES=$((FAILURES + 1)); fi
}
has_header "content-security-policy: default-src 'self'; script-src 'self'"
has_header "frame-ancestors 'none'"
# Studio PUTs file bytes to the upload link, so the policy must name that origin (EXC-809, EXC-1076).
has_header "connect-src 'self' $STORAGE_ORIGIN;"
has_header "x-frame-options: DENY"
has_header "x-content-type-options: nosniff"
has_header "referrer-policy: strict-origin-when-cross-origin"

PORT=$FENCED_PORT
expect "an upload from outside the Studio allowlist is refused" " 403" $UPLOAD 2

[ "$FAILURES" -eq 0 ] && echo "all single-host /api upload cases passed" || { echo "$FAILURES failure(s)"; exit 1; }
