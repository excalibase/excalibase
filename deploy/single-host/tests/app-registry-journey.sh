# Sourced by boot-smoke.sh with APP_REGISTRY=1, after the first project (EXC-677): the registry of built
# images runs beside provisioning, which pushes an image to it and reads it back with the install's own key;
# it takes nothing without a token, is not published, keeps its images on the capped disk, cannot be reached
# by a tenant database, and a restart keeps the key. Needs from boot-smoke.sh: ok ko DOCKER COMPOSE P TC
# REGISTRY_ROOT ENGINE.

registry_check() { $DOCKER exec excalibase-provisioning /bin/excalibase-provisioning app-registry check 2>&1; }
# registry_code <method> <path>: the status zot answers provisioning's container without a token.
registry_code() {
  $DOCKER exec excalibase-provisioning wget -q -S -O /dev/null ${1:+--post-data=} "http://app-registry:5000$2" 2>&1 | awk '$1 ~ /^HTTP/ {print $2; exit}'
}
registry_key_sum() { $DOCKER exec excalibase-provisioning sha256sum /var/lib/excalibase-app-registry/key/token.key 2>/dev/null | awk '{print $1}'; }

app_registry_journey() {
  local out code ip reach ports sum disk held owner mapped
  echo "== app registry"
  [ "$($DOCKER inspect excalibase-app-registry-key --format '{{.State.ExitCode}}' 2>/dev/null)" = 0 ] \
    && ok "the registry's key was made by the one-shot" || ko "app-registry-key: $($DOCKER logs excalibase-app-registry-key 2>&1 | tail -3)"
  [ "$($DOCKER inspect excalibase-app-registry-disk --format '{{.State.ExitCode}}' 2>/dev/null)" = 0 ] \
    && ok "the registry's disk was found mounted before zot started" || ko "app-registry-disk: $($DOCKER logs excalibase-app-registry-disk 2>&1 | tail -3)"
  for _ in $(seq 30); do [ "$(registry_code '' /v2/)" = 401 ] && break; sleep 2; done

  out=$(registry_check)
  case "$out" in *"took a push, gave it back and removed it: sha256:"*) ok "provisioning pushed an image and pulled it back with its own key" ;; *) ko "app-registry check: $out" ;; esac

  code=$(registry_code post /v2/proj-smoke/api/blobs/uploads/)
  [ "$code" = 401 ] && ok "a push without a token is refused (401)" || ko "a push without a token answered '$code'"
  code=$(registry_code '' /v2/_catalog)
  [ "$code" = 401 ] && ok "the catalog without a token is refused (401)" || ko "the catalog without a token answered '$code'"

  ports=$($DOCKER port excalibase-app-registry 2>/dev/null)
  [ -z "$ports" ] && ok "the registry is not published" || ko "the registry is published: $ports"
  [ "$($DOCKER inspect excalibase-app-registry --format '{{range $k,$v := .NetworkSettings.Networks}}{{$k}} {{end}}')" = "excalibase-registry " ] \
    && ok "the registry is on its own network only" || ko "the registry's networks: $($DOCKER inspect excalibase-app-registry --format '{{range $k,$v := .NetworkSettings.Networks}}{{$k}} {{end}}')"
  [ "$($DOCKER network inspect excalibase-registry --format '{{.Internal}} {{len .Containers}}')" = "true 2" ] \
    && ok "that network is internal and holds provisioning and the registry alone" \
    || ko "excalibase-registry: $($DOCKER network inspect excalibase-registry --format '{{.Internal}} {{range .Containers}}{{.Name}} {{end}}')"

  # A tenant database is on another bridge: the registry's address does not answer it.
  ip=$($DOCKER inspect excalibase-app-registry --format '{{(index .NetworkSettings.Networks "excalibase-registry").IPAddress}}')
  reach='timeout 5 bash -c "exec 3<>/dev/tcp/$0/$1" 2>/dev/null && echo open || echo closed'
  case "$($DOCKER exec "$TC" bash -c "$reach" "$ip" 5000 2>&1)" in
    *closed*) ok "a tenant database cannot reach the registry at $ip:5000" ;;
    *) ko "a tenant database reached the registry at $ip:5000" ;;
  esac

  # The images are on the capped disk, and nowhere in the container's own layer.
  disk=$($DOCKER inspect excalibase-app-registry --format '{{range .Mounts}}{{if eq .Destination "/var/lib/registry"}}{{.Source}}{{end}}{{end}}')
  [ "$disk" = "$REGISTRY_ROOT" ] && findmnt -n --mountpoint "$REGISTRY_ROOT" >/dev/null \
    && ok "the registry stores on the capped disk $REGISTRY_ROOT ($(findmnt -n --mountpoint "$REGISTRY_ROOT" -o FSTYPE | tr -d ' '))" \
    || ko "the registry's store is '$disk', want the mount $REGISTRY_ROOT"
  # Read from a container: the disk belongs to the registry's user, not to whoever runs this.
  held=$($DOCKER run --rm --network none -v "$REGISTRY_ROOT:/d:ro" "$(mirror_ref docker.io/library/alpine:3.20@sha256:d9e853e87e55526f6b2917df91a2115c36dd7c696a35be12163d44e6e2a4b6bc)" \
    sh -c 'ls -A /d/store/excalibase-selfcheck 2>/dev/null; df -k /d | awk "END {print \"kb=\" \$2}"' 2>&1)
  case "$held" in *probe*) ok "the pushed image is on that disk (${held##*kb=} KiB in all)" ;; *) ko "nothing of the push is on $REGISTRY_ROOT: $held" ;; esac
  [ "$($DOCKER inspect excalibase-app-registry --format '{{.HostConfig.ReadonlyRootfs}} {{.Config.User}}')" = "true 65533:65533" ] \
    && ok "the registry runs unprivileged on a read-only root" || ko "the registry's root or user: $($DOCKER inspect excalibase-app-registry --format '{{.HostConfig.ReadonlyRootfs}} {{.Config.User}}')"

  # Rootless Podman: on the host the registry is neither root nor the platform's user, but the id its uid 65533 maps to.
  if [ "$ENGINE" = podman ]; then
    owner=$(stat -c %u "$REGISTRY_ROOT/store" 2>/dev/null)
    mapped=$(podman unshare awk '$1 <= 65533 && 65533 < $1 + $3 {printf "%.0f", $2 + 65533 - $1}' /proc/self/uid_map)
    [ -n "$owner" ] && [ "$owner" = "$mapped" ] && [ "$owner" != 0 ] && [ "$owner" != "$(id -u)" ] \
      && ok "on the host the registry's files belong to uid $owner, not to root or the platform's user" \
      || ko "the registry's files belong to uid '$owner' on the host, want $mapped"
  else
    owner=$(stat -c %u "$REGISTRY_ROOT/store" 2>/dev/null)
    [ "$owner" = 65533 ] && ok "on the host the registry's files belong to uid 65533, which nothing else runs as" \
      || ko "the registry's files belong to uid '$owner' on the host, want 65533"
  fi

  # A restart of everything keeps the key: a new one would retire every project's pull credential.
  sum=$(registry_key_sum)
  $COMPOSE $P up -d --force-recreate app-registry-key app-registry-disk app-registry >/dev/null 2>&1
  for _ in $(seq 30); do [ "$(registry_code '' /v2/)" = 401 ] && break; sleep 2; done
  [ -n "$sum" ] && [ "$(registry_key_sum)" = "$sum" ] && ok "the signing key is kept across a restart" || ko "the signing key changed: $sum -> $(registry_key_sum)"
  out=$(registry_check)
  case "$out" in *"took a push, gave it back and removed it: sha256:"*) ok "the registry still takes provisioning's tokens after the restart" ;; *) ko "app-registry check after the restart: $out" ;; esac
  logs_have excalibase-provisioning "PRIVATE KEY" && ko "provisioning logged the signing key" || ok "the signing key is in no log"
}
app_registry_journey
