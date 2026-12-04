#!/usr/bin/env sh
# Builds the runtime image and deploys v2 functions into it with no network
# (EXC-518): what a function imports must already be in the image.
#
#   sh deno-server/scripts/image-offline-test.sh
set -eu
DIR=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
IMAGE=${IMAGE:-excalibase/deno-runtime:offline-test}
NAME=deno-offline-test-$$
docker build -q --build-arg "HUB_MIRROR=${IMAGE_MIRROR:+${IMAGE_MIRROR%/}/}" -t "$IMAGE" "$DIR" > /dev/null
# EXC-965: the secret reaches the runtime as the platform gives it, in a file, with no RUNTIME_SECRET in its environment.
SECRET_FILE=$(mktemp)
trap 'docker rm -f "$NAME" > /dev/null 2>&1 || true; rm -f "$SECRET_FILE"' EXIT
printf 'offline\n' > "$SECRET_FILE"
chmod 644 "$SECRET_FILE"
docker run -d --name "$NAME" --network none -e RUNTIME_SECRET_FILE=/run/secrets/runtime-secret -e EXCALIBASE_FUNCTIONS_V2=1 -e EXCALIBASE_MEMORY_LIMIT_BYTES=268435456 \
  -v "$SECRET_FILE:/run/secrets/runtime-secret:ro" -v "$DIR/test/image/offline-functions.ts:/tmp/offline-functions.ts:ro" "$IMAGE" > /dev/null
for _ in $(seq 1 30); do
  docker exec "$NAME" deno eval 'await fetch("http://localhost:8000/health")' > /dev/null 2>&1 && break
  sleep 1
done
docker exec -e RUNTIME_SECRET=offline "$NAME" deno run -A /tmp/offline-functions.ts
# EXC-336: the Cache API must be closed in this image, whatever Deno version it
# ships. A nested worker's caches.open().put() has to fail.
docker cp "$DIR/test/image/cache-closed.ts" "$NAME:/tmp/cache-closed.ts"
docker exec "$NAME" deno run -A --unstable-worker-options /tmp/cache-closed.ts
