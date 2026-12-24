#!/bin/sh
# Studio's page must be revalidated on every load, while hashed assets cache for long:
# index.html (and the SPA fallback) answer Cache-Control: "public, no-cache, no-transform" (no-transform keeps a
# proxy in front from adding its own script, which the page policy then blocks), /assets/* answer
# "public, max-age=..., immutable", and a missing /assets/* file is a real 404, never the
# SPA page (a stale page asking for a renamed chunk got HTML back and failed with
# "Failed to fetch dynamically imported module").
# Runs the real nginx config in a container.
#   sh frontend/tests/cache-headers.test.sh
set -u
DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
IMAGE=${NGINX_IMAGE:-${IMAGE_MIRROR:+$IMAGE_MIRROR/}nginx:1.29-alpine}
WORK=$(mktemp -d)
NAME="cache-headers-test-$$"
PORT=$((27800 + $$ % 500))
trap 'docker rm -fv "$NAME" >/dev/null 2>&1; rm -rf "$WORK"' EXIT
FAILURES=0

fail() { echo "   FAIL $1"; FAILURES=$((FAILURES + 1)); }
pass() { echo "   PASS $1"; }

mkdir -p "$WORK/html/assets"
echo '<!doctype html><title>Studio</title>' > "$WORK/html/index.html"
echo 'console.log(1)' > "$WORK/html/assets/index-abc12345.js"
sed 's/__DNS_RESOLVER__/127.0.0.11/' "$DIR/../nginx.conf" > "$WORK/default.conf"
chmod -R a+rX "$WORK"
docker run -d --name "$NAME" -p "127.0.0.1:$PORT:80" \
  -v "$WORK/default.conf:/etc/nginx/conf.d/default.conf:ro" -v "$WORK/html:/usr/share/nginx/html:ro" "$IMAGE" >/dev/null || { echo "could not start $IMAGE"; exit 1; }
for _ in $(seq 1 30); do curl -fs "http://127.0.0.1:$PORT/" >/dev/null 2>&1 && break; sleep 1; done

headers() { curl -si "http://127.0.0.1:$PORT$1" | tr -d '\r'; }
cache_control() { headers "$1" | grep -i '^cache-control:' | tr 'A-Z' 'a-z'; }

# The page and the SPA fallback are revalidated every time.
for path in / /index.html /admin /some/deep/route; do
  if [ "$(cache_control "$path")" = "cache-control: public, no-cache, no-transform" ]; then pass "$path is no-cache, not to be rewritten"; else fail "$path Cache-Control: '$(cache_control "$path")'"; fi
done
# Hashed assets stay long-lived and immutable.
cc=$(cache_control /assets/index-abc12345.js)
case $cc in
  *public*max-age=31536000*immutable*) pass "existing asset is immutable" ;;
  *) fail "existing asset Cache-Control: '$cc'" ;;
esac
if headers /assets/index-abc12345.js | head -1 | grep -q ' 200'; then pass "existing asset is 200"; else fail "existing asset is not 200"; fi
# A missing asset is a real 404, not the SPA page, and is not cached as immutable.
for path in /assets/Missing-deadbeef.js /assets/nested/gone.css; do
  if headers "$path" | head -1 | grep -q ' 404'; then pass "$path is 404"; else fail "$path status: $(headers "$path" | head -1)"; fi
  if curl -s "http://127.0.0.1:$PORT$path" | grep -qi '<title>Studio</title>'; then fail "$path served the SPA page"; else pass "$path does not serve the SPA page"; fi
  if cache_control "$path" | grep -q immutable; then fail "$path 404 is cached immutable"; else pass "$path 404 not immutable"; fi
done
# Security headers survive on the page and on assets.
for path in / /assets/index-abc12345.js; do
  if headers "$path" | grep -qi '^x-robots-tag: noindex, nofollow$' && headers "$path" | grep -qi '^x-content-type-options: nosniff$'; then pass "$path keeps its page headers"; else fail "$path lost page headers"; fi
done

[ "$FAILURES" -eq 0 ] || { echo "$FAILURES failure(s)"; exit 1; }
echo "cache headers ok"
