#!/usr/bin/env bash
# EXC-578: the bundled store, set up by the real objectstore-setup.sh, hands out STS sessions narrowed to one
# project's prefix (server-go objectcreds), and a session cannot read, list, write, delete or overwrite
# outside it, including DeleteObjects and PutObject ?versionId with dot-segment keys. Runs the live Go tests
# against the pinned image, with the bucket unversioned and again versioned. Creates exc578-scope-*
# containers, a network and a volume, and removes them on exit.
#
#   flock /tmp/claude-1000/heavy.lock bash deploy/single-host/tests/objectstore-scope-live.sh
#   STORE_IMAGE=docker.io/rustfs/rustfs:<tag>@sha256:<digest> ...   to try another build
set -euo pipefail

DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
DOCKER=${DOCKER:-docker}
P=exc578-scope
STORE_IMAGE=${STORE_IMAGE:-$(sed -n 's#^ *image: \(docker.io/rustfs/rustfs:[^ ]*\)$#\1#p' "$DIR/../compose.yaml")}
RC_IMAGE=$(sed -n 's#^ *image: \(docker.io/rustfs/rc:[^ ]*\)$#\1#p' "$DIR/../compose.yaml")
[ -n "$STORE_IMAGE" ] && [ -n "$RC_IMAGE" ] || { echo "FAIL no image in compose.yaml" >&2; exit 1; }
ROOT_SECRET=$(openssl rand -hex 24)
BACKUPS_SECRET=$(openssl rand -hex 24)
FILES_SECRET=$(openssl rand -hex 24)
cleanup() {
  $DOCKER rm -f $P-store >/dev/null 2>&1 || true
  $DOCKER volume rm $P-data >/dev/null 2>&1 || true
  $DOCKER network rm $P-net >/dev/null 2>&1 || true
}
trap cleanup EXIT
cleanup
$DOCKER network create $P-net >/dev/null
$DOCKER volume create $P-data >/dev/null
$DOCKER run -d --name $P-store --network $P-net --network-alias objectstore -p 127.0.0.1::9000 \
  --cap-drop ALL --security-opt no-new-privileges:true -v $P-data:/data \
  -e RUSTFS_ACCESS_KEY=excalibase-root -e RUSTFS_SECRET_KEY="$ROOT_SECRET" -e RUSTFS_VOLUMES=/data \
  -e RUSTFS_ADDRESS=:9000 -e RUSTFS_CONSOLE_ENABLE=false "$STORE_IMAGE" >/dev/null
PORT=$($DOCKER port $P-store 9000/tcp | head -1 | sed 's/.*://')

echo "== setup, as the install does it"
$DOCKER run --rm --network $P-net --entrypoint sh --cap-drop ALL --security-opt no-new-privileges:true \
  -e HOME=/tmp -e ENDPOINT=http://objectstore:9000 -e ROOT_ID=excalibase-root -e ROOT_SECRET="$ROOT_SECRET" \
  -e BACKUPS_ID=excalibase-backups -e BACKUPS_SECRET="$BACKUPS_SECRET" -e BACKUPS_BUCKET=excalibase-backups \
  -e FILES_ID=excalibase-files -e FILES_SECRET="$FILES_SECRET" -e FILES_BUCKET=excalibase-storage -e CORS_ORIGINS='*' \
  -v "$DIR/../objectstore-setup.sh:/objectstore-setup.sh:ro" "$RC_IMAGE" /objectstore-setup.sh | tail -1

run_live() {
  (cd "$DIR/../../../server-go" && STS_PARENT_KEY=excalibase-backups STS_PARENT_SECRET="$BACKUPS_SECRET" \
    STS_ENDPOINT=http://127.0.0.1:$PORT STS_BUCKET=excalibase-backups \
    go test -tags=live ./internal/objectcreds/ -run 'TestLiveSTS' -count=1 -v 2>&1 | sed "s/$BACKUPS_SECRET/***/g") || return 1
}
echo "== sessions stay in their prefix (bucket unversioned)"
run_live
echo "== and with versioning on"
$DOCKER run --rm --network $P-net --entrypoint sh -e HOME=/tmp -e ROOT_SECRET="$ROOT_SECRET" "$RC_IMAGE" \
  -c 'rc alias set s http://objectstore:9000 excalibase-root "$ROOT_SECRET" >/dev/null && rc bucket version enable s/excalibase-backups'
run_live
echo "ok   object store scope holds on $STORE_IMAGE"
