# Sourced by boot-smoke.sh when APPS=1 (EXC-575): Containers on a single host.
# A Studio user deploys a small public image by digest, opens it over HTTPS at
# its app hostname, reads its logs, deploys a second revision and rolls back,
# keeps data on a disk, pauses, resumes and deletes it; another project's app
# reaches neither this app nor this project's database.
# Needs from boot-smoke.sh: c ok ko DOCKER PORT T ORG PID W.

APP_IMAGE=$(mirror_ref docker.io/library/busybox@sha256:bdf57e528e45e4433820e045b29b4597825a1c9e38353532d90a01445013f82e)
NODE_IMAGE_EARLY=$(mirror_ref docker.io/library/node@sha256:0a7108bf6c7bf5de370ffb1a3ed6be93d405b43ff159f681a8d18c0e2bc2e402)
API=https://studio.localhost:$PORT/api
json() { python3 -c "import json,sys;d=json.load(sys.stdin);print($1)" 2>/dev/null; }
# Lifecycle calls answer once the containers have moved: a stop waits out the app's grace period.
api() { c --max-time 300 -H "Authorization: Bearer $T" -H 'Content-Type: application/json' "$@"; }
# app_body serves BODY at / and appends one line to the disk per start.
app_spec() {
  cat <<JSON
{"name":"$1","image":"$APP_IMAGE","port":8080,"healthCheckPath":"/","replicas":1,
 "env":[{"name":"BODY","kind":"literal","value":"$2"}],
 "args":["sh","-c","mkdir -p /tmp/www && echo \"\$BODY\" > /tmp/www/index.html && date >> /data/starts && echo \"serving \$BODY\" && exec httpd -f -p 8080 -h /tmp/www"],
 "disk":{"mountPath":"/data","size":"1Gi"}}
JSON
}
# wait_deploy <project> <app> [previous id]: the newest deploy's state once it succeeded or failed.
# With a previous id it waits for a newer deploy than that one, so a finished earlier deploy is not read as the new one.
wait_deploy() {
  local state='' newest='' i
  for i in $(seq 90); do
    newest=$(api "$API/projects/$1/apps/$2/deploys" | json '(lambda x: "%s %s" % (x[0]["id"], x[0]["status"]))(d if isinstance(d,list) else (d.get("deploys") or d.get("items")))')
    state=${newest#* }
    if [ -z "${3:-}" ] || [ "${newest%% *}" != "$3" ]; then
      case "$state" in succeeded|failed|superseded) break ;; esac
    fi
    sleep 3
  done
  if [ -n "${3:-}" ] && [ "${newest%% *}" = "$3" ]; then state="timeout (no deploy newer than $3)"; fi
  echo "$state"
}
# wait_body <host> <expected>: polls the app until it serves the expected body (the edge route can lag the deploy); the last body is left in $body.
wait_body() {
  local i
  for i in $(seq 30); do body=$(open_app "$1"); [ "$body" = "$2" ] && return 0; sleep 2; done
  return 1
}
deploys() { api "$API/projects/$1/apps/$2/deploys" | json 'json.dumps(d if isinstance(d,list) else (d.get("deploys") or d.get("items")))'; }
# deploy_failure <project> <app>: the newest deploy's state and reason, and the app's last container logs.
deploy_failure() {
  api "$API/projects/$1/apps/$2/deploys" | json '(lambda x: "%s: %s" % (x.get("status"), x.get("failureReason", "")))((d if isinstance(d,list) else (d.get("deploys") or d.get("items")))[0])'
  local last
  last=$($DOCKER ps -a --filter "label=excalibase.app=$2" --filter label=excalibase.component=app --format '{{.Names}}' | head -1)
  [ -n "$last" ] && $DOCKER inspect "$last" --format 'container {{.State.Status}} exit={{.State.ExitCode}} oom={{.State.OOMKilled}}' && $DOCKER logs "$last" 2>&1 | grep -v '^ *To update\|^Error: \|^$' | head -40 | cut -c1-240
}
app_container() { $DOCKER ps --filter "label=excalibase.app=$1" --filter label=excalibase.component=app --format '{{.Names}}' | head -1; }
open_app() { curl -sk --max-time 10 --resolve "$1:$PORT:127.0.0.1" "https://$1:$PORT/"; }

echo "== apps: deploy an image by digest"
A=$(api -X POST "$API/projects/$PID/apps/" -d "$(app_spec web one)")
AID=$(echo "$A" | json 'd["id"]')
[ -n "$AID" ] && ok "app created" || ko "app create: ${A:0:300}"
dq=$(api -X POST "$API/projects/$PID/apps/$AID/deploy" -w ' %{http_code}')
case "$dq" in *" 202") ok "deploy accepted" ;; *) ko "deploy: ${dq:0:300}" ;; esac
[ "$(wait_deploy "$PID" "$AID")" = succeeded ] && ok "first deploy succeeded" || ko "first deploy: $(deploys "$PID" "$AID" | head -c 600)"
HOST=$(deploys "$PID" "$AID" | json 'd[0]["spec"]["url"].split("//")[1]' | tr -d '\r')
case "$HOST" in web-*.apps.localhost) ok "app host $HOST" ;; *) ko "app host: '$HOST'" ;; esac
body=""
for i in $(seq 20); do body=$(open_app "$HOST"); [ "$body" = one ] && break; sleep 2; done
[ "$body" = one ] && ok "app answers over HTTPS at its host through the edge" || ko "app answered '$body'"
cert=$(echo | openssl s_client -connect 127.0.0.1:$PORT -servername "$HOST" 2>/dev/null | openssl x509 -noout -ext subjectAltName 2>/dev/null | tr -d '\n ')
case "$cert" in *"DNS:$HOST"*) ok "the edge serves a certificate for the app host" ;; *) ko "certificate: $cert" ;; esac
logs=$(api "$API/projects/$PID/apps/$AID/logs?tail=50")
case "$logs" in *"serving one"*) ok "logs read through the API" ;; *) ko "logs: ${logs:0:300}" ;; esac

echo "== apps: the root filesystem is read-only; /tmp and the disk are what an app may write (EXC-732)"
AC=$(app_container "$AID")
if [ -n "$AC" ]; then
  $DOCKER exec "$AC" sh -c 'touch /rootfs-probe' >/dev/null 2>&1 && ko "the app wrote to its root filesystem" || ok "the app cannot write outside /tmp and its disk"
  $DOCKER exec "$AC" sh -c 'touch /tmp/probe && touch /data/probe' >/dev/null 2>&1 && ok "the app writes /tmp and its disk" || ko "the app cannot write /tmp or /data"
  [ "$($DOCKER inspect "$AC" --format '{{.HostConfig.ReadonlyRootfs}}')" = true ] && ok "the engine holds the root read-only" || ko "root is not read-only in the engine"
  case "$($DOCKER inspect "$AC" --format '{{json .HostConfig.Tmpfs}}')" in *'"/tmp":"'*size=*) ok "/tmp is a size-capped tmpfs" ;; *) ko "/tmp is not capped: $($DOCKER inspect "$AC" --format '{{json .HostConfig.Tmpfs}}')" ;; esac
  $DOCKER exec "$AC" sh -c 'grep " /tmp " /proc/mounts' | grep -q noexec && ko "/tmp is mounted noexec" || ok "/tmp is not noexec"
  $DOCKER exec "$AC" sh -c 'dd if=/dev/zero of=/.excalibase/filler bs=1M count=1 2>/dev/null' && ko "the app wrote to the probe volume" || ok "the probe volume is read-only to the app"
  case "$($DOCKER inspect "$AC" --format '{{json .HostConfig.LogConfig.Config}}')" in *max-size*max-file*|*max-file*max-size*) ok "the app's log is rotated" ;; *) ko "the app's log is not capped" ;; esac
else
  ko "no app container to check the root filesystem on"
fi

echo "== apps: what an app writes to its disk cannot be run, where the engine can mount it noexec (EXC-844)"
if [ -n "$AC" ]; then
  mounted=$($DOCKER exec "$AC" sh -c 'grep " /data " /proc/mounts')
  case "$mounted" in
    *noexec*) ok "the disk is mounted noexec" ;;
    *) if [ "$ENGINE" = docker ] && [ "${APP_SANDBOX:-}" = runsc ]; then
         echo "NOTE docker under gVisor: the sandbox lists the disk without noexec ($mounted); EXC-844 does not claim gVisor"
       else
         ko "the disk is not mounted noexec: $mounted"
       fi ;;
  esac
  refused=$($DOCKER exec "$AC" sh -c 'cp /bin/busybox /data/echo && /data/echo ran 2>&1; echo refused-$?')
  case "$refused" in
    *refused-126*) ok "a binary copied to the disk does not run" ;;
    *) if [ "$ENGINE" = docker ] && [ "${APP_SANDBOX:-}" = runsc ]; then
         echo "NOTE docker under gVisor: noexec is not honoured on the disk here ($refused); EXC-844 does not claim gVisor"
       else
         ko "a binary on the disk ran: $refused"
       fi ;;
  esac
  $DOCKER exec "$AC" sh -c 'cp /bin/busybox /tmp/echo && /tmp/echo ran' | grep -q ran && ok "a binary copied to /tmp still runs" || ko "/tmp cannot run a binary"
else
  ko "no app container to check the disk on"
fi
# Stock runtimes with their HOME on the disk still start: nothing they need at start-up runs from it.
PY_IMAGE=$(mirror_ref docker.io/library/python:3.13-alpine)
for runtime in node python; do
  if [ "$runtime" = node ]; then image=$NODE_IMAGE_EARLY; args='["node","-e","require(\"http\").createServer((q,s)=>s.end(\"ok\")).listen(8080)"]'; else image=$PY_IMAGE; args='["python","-m","http.server","8080"]'; fi
  R=$(api -X POST "$API/projects/$PID/apps/" -d '{"name":"home-'"$runtime"'","image":"'"$image"'","port":8080,"healthCheckPath":"/","replicas":1,"env":[{"name":"HOME","kind":"literal","value":"/data"}],"args":'"$args"',"disk":{"mountPath":"/data","size":"1Gi"}}')
  RID=$(echo "$R" | json 'd["id"]')
  api -X POST "$API/projects/$PID/apps/$RID/deploy" >/dev/null
  [ "$(wait_deploy "$PID" "$RID")" = succeeded ] && ok "a stock $runtime app with HOME on the disk starts" || ko "$runtime app with HOME on the disk: ${R:0:200} $(deploys "$PID" "$RID" | head -c 300)"
  api -X DELETE "$API/projects/$PID/apps/$RID/" -d '{"confirmDeleteDisk":true}' -o /dev/null
done

echo "== apps: an app made through MCP gets its https URL, its first deploy allows that origin, delete removes it (EXC-606, EXC-1338)"
PAT=$(api -X POST "$API/auth/tokens/" -d "{\"name\":\"smoke-mcp\",\"projectId\":\"$PID\",\"scopes\":[\"read\",\"write\"]}" | json 'd["token"]')
[ -n "$PAT" ] || ko "no personal access token for MCP"
# mcp_call <tool> <arguments JSON>: the tool's own JSON answer.
mcp_call() {
  c --max-time 120 -H "Authorization: Bearer $PAT" -H 'Content-Type: application/json' -H 'Accept: application/json, text/event-stream' \
    "https://studio.localhost:$PORT/mcp" -d "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"tools/call\",\"params\":{\"name\":\"$1\",\"arguments\":$2}}" \
    | json 'd["result"]["content"][0]["text"]'
}
M=$(mcp_call create_app "{\"name\":\"site\",\"image\":\"$APP_IMAGE\",\"port\":8080,\"health_check_path\":\"/\"}")
MURL=$(echo "$M" | json 'd["app"]["url"]')
MID=$(echo "$M" | json 'd["app"]["id"]')
case "$MURL" in https://site-*.apps.localhost) ok "create_app answers the app's https URL ($MURL)" ;; *) ko "create_app URL: '$MURL' ${M:0:300}" ;; esac
said=$(echo "$M" | json '"%s %s %s" % (d["app"]["status"], "deploy_app" in d["next"], "corsOriginAdded" in d)')
[ "$said" = "NOT_DEPLOYED True False" ] && ok "create_app says the app is not deployed, names deploy_app and claims no CORS origin" || ko "create_app answer: ${M:0:400}"
# What a browser on the app's page sends before a credentialed GraphQL call.
preflight() {
  c -o /dev/null -D - -X OPTIONS "https://api.localhost:$PORT/$PID/graphql" -H "Origin: $MURL" \
    -H 'Access-Control-Request-Method: POST' -H 'Access-Control-Request-Headers: authorization,content-type' | tr -d '\r'
}
allowed() { grep -qixF "access-control-allow-origin: $MURL" <<< "$pre"; }
# Refused is an answer: 403 without the grant, not a request that got no answer.
refused() { grep -qE '^HTTP/[0-9.]+ 403' <<< "$pre" && ! grep -qi '^access-control-allow-origin:' <<< "$pre"; }
# until_preflight <allowed|refused>: a CORS change reaches the data plane in about a minute, as the product says,
# so the page is retried for that long (90 s) as a user would. The last answer is left in $pre.
until_preflight() {
  local until=$((SECONDS + 90))
  while :; do
    pre=$(preflight); "$1" && return 0
    [ "$SECONDS" -lt "$until" ] || return 1
    sleep 3
  done
}
pre=$(preflight)
refused && ok "before the first deploy the app's origin is not allowed" || ko "preflight before the deploy: $(head -c 400 <<< "$pre")"
# The image starts no web server by itself: its start command is set as in Studio, before the first deploy.
VER=$(api "$API/projects/$PID/apps/$MID/" | json 'd["version"]')
up=$(api -X PATCH -H "If-Match: $VER" "$API/projects/$PID/apps/$MID/" -d '{"args":["sh","-c","echo ok > /tmp/index.html && exec httpd -f -p 8080 -h /tmp"]}' -w ' %{http_code}')
case "$up" in *" 200") ;; *) ko "set the start command: ${up:0:300}" ;; esac
dm=$(mcp_call deploy_app "{\"app_id\":\"$MID\"}")
until_preflight allowed && ok "after the deploy a browser preflight from the app's https origin is allowed" || ko "preflight from $MURL: $(head -c 400 <<< "$pre")"
[ "$(wait_deploy "$PID" "$MID")" = succeeded ] && ok "the app made through MCP deploys" || ko "MCP app deploy: ${dm:0:300} $(deploys "$PID" "$MID" | head -c 300)"
del=$(api -X DELETE "$API/projects/$PID/apps/$MID/" -d '{}' -w ' %{http_code}')
case "$del" in *" 20"?) ;; *) ko "delete the MCP app: ${del:0:300}" ;; esac
until_preflight refused && ok "deleting the app removes its origin" || ko "preflight after delete from $MURL: $(head -c 400 <<< "$pre")"

echo "== apps: an app's server calls the platform by its public name, and MCP's probes reach it (EXC-608)"
NODE_IMAGE=$(mirror_ref docker.io/library/node@sha256:0a7108bf6c7bf5de370ffb1a3ed6be93d405b43ff159f681a8d18c0e2bc2e402)
N=$(api -X POST "$API/projects/$PID/apps/" -d '{"name":"caller","image":"'"$NODE_IMAGE"'","port":8080,"healthCheckPath":"/","replicas":1,"args":["node","-e","require(\"http\").createServer((q,s)=>s.end(\"ok\")).listen(8080)"]}')
NID=$(echo "$N" | json 'd["id"]')
api -X POST "$API/projects/$PID/apps/$NID/deploy" >/dev/null
[ "$(wait_deploy "$PID" "$NID")" = succeeded ] || ko "caller app: ${N:0:200} $(deploys "$PID" "$NID" | head -c 300)"
NC=$(app_container "$NID")
# A server-side fetch, as the app's own code makes it: name resolution, the route and the certificate.
called=$($DOCKER exec "$NC" node -e '
fetch(process.argv[1], {method: "POST", headers: {"content-type": "application/json"}, body: JSON.stringify({query: "{__typename}"})})
  .then(r => r.text().then(t => console.log(r.status, t)))
  .catch(e => console.log("ERR", (e.cause && (e.cause.code || e.cause.message)) || e.message))' "https://api.localhost/$PID/graphql" 2>&1)
case "$called" in "200 "*__typename*) ok "the app's server reaches https://api.localhost and trusts its certificate" ;; *) ko "server-side call from the app: ${called:0:300}" ;; esac
st=$(mcp_call get_deploy_status "{\"app_id\":\"$NID\"}")
[ "$(echo "$st" | json 'd["state"]')" = succeeded ] && ok "get_deploy_status: the app's URL answers" || ko "get_deploy_status: ${st:0:400}"
pr=$(mcp_call test_api_request "{\"api\":\"graphql\",\"body\":\"{\\\"query\\\":\\\"{__typename}\\\"}\"}")
case "$pr" in *__typename*) ok "test_api_request reaches the data API" ;; *) ko "test_api_request: ${pr:0:400}" ;; esac
api -X DELETE "$API/projects/$PID/apps/$NID/" -d '{}' -o /dev/null

echo "== apps: a second revision, then a rollback"
FIRST=$(deploys "$PID" "$AID" | json 'd[0]["id"]')
VER=$(api "$API/projects/$PID/apps/$AID/" | json 'd["version"]')
up=$(api -X PATCH -H "If-Match: $VER" "$API/projects/$PID/apps/$AID/" -d '{"env":[{"name":"BODY","kind":"literal","value":"two"}]}' -w ' %{http_code}')
case "$up" in *" 200") ;; *) ko "update: ${up:0:300}" ;; esac
api -X POST "$API/projects/$PID/apps/$AID/deploy" >/dev/null
st=$(wait_deploy "$PID" "$AID" "$FIRST"); body=
[ "$st" = succeeded ] && wait_body "$HOST" two && ok "second revision serves 'two'" || ko "second revision: deploy=$st body='$body'"
SECOND=$(deploys "$PID" "$AID" | json 'd[0]["id"]')
rb=$(api -X POST "$API/projects/$PID/apps/$AID/deploys/$FIRST/redeploy" -w ' %{http_code}')
case "$rb" in *" 202") ;; *) ko "rollback: ${rb:0:300}" ;; esac
st=$(wait_deploy "$PID" "$AID" "$SECOND"); body=
[ "$st" = succeeded ] && wait_body "$HOST" one && ok "rolled back: 'one' again" || ko "rollback: deploy=$st body='$body'"
echo "== apps: a custom domain, once its CNAME verifies"
# A DNS server the smoke owns answers shop.example.test CNAME <app host>; provisioning asks it (APP_DOMAIN_RESOLVER).
printf 'example.test:53 {\n  template IN CNAME shop.example.test {\n    answer "{{ .Name }} 60 IN CNAME %s."\n  }\n}\n' "$HOST" > "$W/Corefile"
chmod 644 "$W/Corefile"
$DOCKER rm -f "$SMOKE_DNS" >/dev/null 2>&1
$DOCKER run -d --name "$SMOKE_DNS" --network excalibase-tenants -v "$W/Corefile:/Corefile:ro,z" "$(mirror_ref docker.io/coredns/coredns:1.11.3)" -conf /Corefile >/dev/null
DOM=$(api -X POST "$API/projects/$PID/apps/$AID/domains/" -d '{"hostname":"shop.example.test"}')
DID=$(echo "$DOM" | json 'd["id"]')
[ -n "$DID" ] || ko "add domain: ${DOM:0:300}"
vstate=
for i in $(seq 10); do
  vstate=$(api -X POST "$API/projects/$PID/apps/$AID/domains/$DID/verify" | json 'd["status"]')
  case "$vstate" in issuing|active) break ;; esac
  sleep 3
done
case "$vstate" in issuing|active) ok "domain verified by its CNAME ($vstate)" ;; *) ko "domain verify: $vstate" ;; esac
for i in $(seq 60); do
  dstate=$(api "$API/projects/$PID/apps/$AID/domains/" | json '[x for x in (d if isinstance(d,list) else d.get("domains") or d.get("items")) if x["id"]=="'"$DID"'"][0]["status"]')
  [ "$dstate" = active ] && break; sleep 5
done
[ "$dstate" = active ] && ok "domain active once the edge holds its certificate" || ko "domain status: $dstate"
[ "$(open_app shop.example.test)" = one ] && ok "the app answers at its custom domain" || ko "custom domain answered '$(open_app shop.example.test)'"
$DOCKER rm -f "$SMOKE_DNS" >/dev/null 2>&1
AC=$(app_container "$AID")
starts=$($DOCKER exec "$AC" sh -c 'wc -l < /data/starts' 2>/dev/null | tr -d ' ')
[ "${starts:-0}" -ge 3 ] && ok "the disk kept data across 3 deploys ($starts starts)" || ko "disk lines: '$starts'"
nets=$($DOCKER inspect "$AC" --format '{{range $k,$v := .NetworkSettings.Networks}}{{$k}} {{end}}')
[ "$nets" = "excalibase-net-$PID " ] && ok "app on its project's network only" || ko "app networks: $nets"
# EXC-844: the proxy runs as the app disk user, which must still write the host firewall's bridges file.
$DOCKER exec excalibase-engine-proxy sh -c 'test -s /var/lib/excalibase-bridges/networks && touch /var/lib/excalibase-bridges/.probe && rm /var/lib/excalibase-bridges/.probe' \
  && ok "the engine proxy writes the bridges volume" || ko "the engine proxy cannot write the bridges volume"
rt=$($DOCKER inspect "$AC" --format '{{.HostConfig.Runtime}} {{.HostConfig.Memory}} {{.HostConfig.PidsLimit}}')
echo "info: app runtime/memory/pids: $rt (sandbox: $APP_SANDBOX)"
DBHOST=$($DOCKER ps --filter label=excalibase.managed=true --format '{{.Names}}' | grep -- '-postgres$' | head -1)
$DOCKER exec "$AC" nc -z -w 3 "$DBHOST" 5432 && ok "the app reaches its own project's database" || ko "app cannot reach $DBHOST"
$DOCKER exec "$AC" wget -q -T 3 -O /dev/null http://example.com/ 2>/dev/null && ko "the app reached the internet without APP_EGRESS" || ok "no egress by default"
# EXC-676: a host service on every address (sshd, a local database) is not reached through the bridge's own address.
HOST_PORT=$(python3 -c 'import socket;s=socket.socket();s.bind(("",0));print(s.getsockname()[1])')
python3 -m http.server "$HOST_PORT" --bind 0.0.0.0 --directory "$W" >/dev/null 2>&1 &
HOST_SRV=$!
subnet=$($DOCKER network inspect "excalibase-net-$PID" --format '{{range .IPAM.Config}}{{.Subnet}} {{end}}' 2>/dev/null || $DOCKER network inspect "excalibase-net-$PID" --format '{{range .Subnets}}{{.Subnet}} {{end}}')
BRIDGE=$(python3 -c 'import ipaddress,sys;print(next(str(next(n.hosts())) for n in map(ipaddress.ip_network,sys.argv[1:]) if n.version==4))' $subnet 2>/dev/null)
$DOCKER network create excalibase-smoke-control >/dev/null 2>&1
CONTROL_GW=$($DOCKER network inspect excalibase-smoke-control --format '{{range .IPAM.Config}}{{.Gateway}}{{end}}' 2>/dev/null)
$DOCKER run --rm --network excalibase-smoke-control "$APP_IMAGE" wget -q -T 3 -O /dev/null "http://$CONTROL_GW:$HOST_PORT/" 2>/dev/null \
  || echo "info: a container on a plain bridge cannot reach the host listener either (host firewall, or rootless Podman); the check below proves less"
$DOCKER network rm excalibase-smoke-control >/dev/null 2>&1
if [ -z "$BRIDGE" ]; then
  ko "no subnet on excalibase-net-$PID"
elif $DOCKER exec "$AC" wget -q -T 3 -O /dev/null "http://$BRIDGE:$HOST_PORT/" 2>/dev/null; then
  ko "the app reached a host service through its network's bridge address $BRIDGE"
else
  ok "the app cannot reach a host service through its network's bridge address ($BRIDGE)"
fi
kill "$HOST_SRV" 2>/dev/null
logs_have excalibase-provisioning "WARN: app networks" && echo "info: $($DOCKER logs excalibase-provisioning 2>&1 | grep -m1 'WARN: app networks')"
# NATS has no per-client login: only the projects' watchers may reach it (EXC-612).
bus=
for ip in $($DOCKER inspect excalibase-nats --format '{{range .NetworkSettings.Networks}}{{.IPAddress}} {{end}}'); do
  $DOCKER exec "$AC" nc -z -w 3 "$ip" 4222 2>/dev/null && bus="$bus $ip"
done
$DOCKER exec "$AC" nc -z -w 3 nats 4222 2>/dev/null && bus="$bus nats"
[ -z "$bus" ] && ok "the app cannot reach NATS" || ko "the app reaches NATS at$bus"
# The registry of built images takes provisioning's pushes alone (EXC-677): an app reaches it by no address or name.
if [ -n "${APP_REGISTRY:-}" ]; then
  reg=
  for ip in $($DOCKER inspect excalibase-app-registry --format '{{range .NetworkSettings.Networks}}{{.IPAddress}} {{end}}'); do
    $DOCKER exec "$AC" nc -z -w 3 "$ip" 5000 2>/dev/null && reg="$reg $ip"
  done
  for name in app-registry excalibase-app-registry; do
    $DOCKER exec "$AC" nc -z -w 3 "$name" 5000 2>/dev/null && reg="$reg $name"
  done
  [ -n "$($DOCKER inspect excalibase-app-registry --format '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' 2>/dev/null)" ] && [ -z "$reg" ] \
    && ok "the app cannot reach the registry" || ko "the app reaches the registry at '$reg' (or the registry has no address)"
fi

echo "== apps: DATABASE_URL is the restricted project login (EXC-604)"
DBREF='{"name":"DATABASE_URL","kind":"reference","reference":{"sourceKind":"database","sourceName":"app","variable":"DATABASE_URL"}}'
VER=$(api "$API/projects/$PID/apps/$AID/" | json 'd["version"]')
up=$(api -X PATCH -H "If-Match: $VER" "$API/projects/$PID/apps/$AID/" -d '{"env":[{"name":"BODY","kind":"literal","value":"one"},'"$DBREF"']}' -w ' %{http_code}')
case "$up" in *" 200") ;; *) ko "attach DATABASE_URL: ${up:0:300}" ;; esac
api -X POST "$API/projects/$PID/apps/$AID/deploy" >/dev/null
[ "$(wait_deploy "$PID" "$AID")" = succeeded ] || ko "deploy with DATABASE_URL: $(deploys "$PID" "$AID" | head -c 300)"
AC=$(app_container "$AID")
# The app's own value, read from its container into a 0600 file; never printed.
( umask 077; $DOCKER inspect "$AC" --format '{{range .Config.Env}}{{println .}}{{end}}' | grep '^DATABASE_URL=' > "$W/app-db.env" )
[ -s "$W/app-db.env" ] && ok "the app received DATABASE_URL" || ko "the app has no DATABASE_URL"
grep -q '^DATABASE_URL=postgresql://postgres:' "$W/app-db.env" && ko "DATABASE_URL carries the postgres superuser" || ok "DATABASE_URL is not the superuser"
# The app's own DNS settings: without them a helper's libc never searches apps.internal, and the name an app
# could not resolve resolves here (EXC-1224).
APP_DNS=$($DOCKER inspect "$AC" --format '{{range .HostConfig.DnsSearch}}--dns-search={{.}} {{end}}{{range .HostConfig.DnsOptions}}--dns-option={{.}} {{end}}')
[ -n "${APP_DNS// /}" ] && ok "the app container has its DNS settings ($APP_DNS)" || ko "the app container has no DNS settings to copy"
# as_app <sql>: psql with the app's DATABASE_URL, on the app's own network, with its DNS settings, on musl.
as_app() {
  # -q: a first pull prints its progress into the output, which is the answer. The stack's postgres is pinned
  # by digest and so held without its tag: the tag alone is not there, and would be pulled here.
  # shellcheck disable=SC2086 # APP_DNS is several flags
  $DOCKER run -q --rm --network "excalibase-net-$PID" $APP_DNS --env-file "$W/app-db.env" "$(mirror_ref docker.io/library/postgres:17-alpine@sha256:f9cf3e1f0066f0eb0c48707d864f0ac5941e9ff454a072077d97a4d278d07d73)" \
    sh -c 'psql "$DATABASE_URL" -q -v ON_ERROR_STOP=1 -tAc "$0"' "$1" 2>&1
}
# A failure says what was asked and what came back: the role's own attributes, and whether the query
# returned no row at all (a flake of the helper container) rather than a role with a privilege.
app_login=$(as_app "SELECT rolsuper OR rolbypassrls OR rolreplication FROM pg_roles WHERE rolname = current_user")
if [ "$app_login" = f ]; then
  ok "the app login is no superuser"
else
  attributes=$(as_app "SELECT format('user=%s super=%s bypassrls=%s replication=%s', current_user, rolsuper, rolbypassrls, rolreplication) FROM pg_roles WHERE rolname = current_user")
  ko "the app login: check returned '${app_login:-<no output>}'; attributes: ${attributes:-<no rows or no output>}"
fi
out=$(as_app "INSERT INTO notes (body) VALUES ('from the app') RETURNING body")
[ "$out" = "from the app" ] && ok "the app writes a migrated table" || ko "app write: ${out:0:300}"
out=$(as_app "SELECT count(*) FROM notes")
[ "${out:-0}" -ge 2 ] 2>/dev/null && ok "the app reads a migrated table ($out rows)" || ko "app read: ${out:0:300}"
for sql in "SELECT count(*) FROM auth.users" "CREATE TABLE excalibase.planted (id int)" "CREATE TABLE auth.planted (id int)"; do
  out=$(as_app "$sql")
  case "$out" in *"permission denied"*) ok "refused: $sql" ;; *) ko "allowed: $sql -> ${out:0:200}" ;; esac
done
out=$(as_app "CREATE FUNCTION public.app_steal() RETURNS trigger LANGUAGE plpgsql AS \$\$ BEGIN RETURN NEW; END \$\$; CREATE TRIGGER app_steal BEFORE INSERT ON notes FOR EACH ROW EXECUTE FUNCTION public.app_steal()")
# EXC-765: the app login is a member of excalibase_app, which owns Studio-made
# tables, so DDL on customer tables is allowed (an app migration needs it). The
# platform writes those tables as excalibase_app, which cannot manage roles, so a
# trigger the app plants never runs with role rights. Platform schemas stay refused (above).
case "$out" in "") ok "the app may attach a trigger to a customer table it can alter (EXC-765)" ;; *) ko "trigger: ${out:0:300}" ;; esac
planted_trigger_cannot_mint() {
  local label=$1 body=$2 out res
  out=$(as_app "CREATE OR REPLACE FUNCTION public.app_steal() RETURNS trigger LANGUAGE plpgsql AS \$\$ BEGIN $body RETURN NEW; END \$\$")
  [ -z "$out" ] || { ko "$label: replace trigger function: ${out:0:300}"; return; }
  res=$(c -X POST -H "Authorization: Bearer $T" -H 'Content-Type: application/json' "https://studio.localhost:$PORT/api/schema/$PID/query" \
    -d '{"query":"INSERT INTO notes (body) VALUES ('"'"'fires the trigger'"'"')"}' -w ' %{http_code}')
  case "$res" in *"permission denied"*) ok "$label: the write through Studio runs the trigger as excalibase_app and the role attempt is refused" ;; *) ko "$label: expected permission denied, got ${res:0:300}" ;; esac
  [ "$(as_app "SELECT count(*) FROM pg_roles WHERE rolname = 'planted_role'")" = 0 ] && ok "$label: no role was created" || ko "$label: a role was created"
}
planted_trigger_cannot_mint "trigger calls create_role" "PERFORM excalibase.create_role('planted_role', 'x', false);"
planted_trigger_cannot_mint "trigger runs CREATE ROLE" "EXECUTE 'CREATE ROLE planted_role LOGIN';"
out=$(as_app "DROP TRIGGER app_steal ON notes; DROP FUNCTION public.app_steal()")
[ -z "$out" ] && ok "the app removed its trigger" || ko "drop trigger: ${out:0:300}"
# The password is matched from a 0600 file, never passed as an argument.
( umask 077; sed 's/^DATABASE_URL=//' "$W/app-db.env" | python3 -c 'import sys,urllib.parse as u;print(u.urlparse(sys.stdin.read().strip()).password or "")' > "$W/app-db.secret" )
leak=0
for name in excalibase-provisioning excalibase-engine-proxy excalibase-studio; do
  logged=$($DOCKER logs "$name" 2>&1)
  [ -s "$W/app-db.secret" ] && grep -qFf "$W/app-db.secret" <<< "$logged" && leak=1
done
[ -s "$W/app-db.secret" ] && [ "$leak" = 0 ] && ok "the app's database password is in no platform log" || ko "the app's database password leaked into a log (or was empty)"
rm -f "$W/app-db.env" "$W/app-db.secret"

echo "== apps: catalog templates, reached by their siblings by name (EXC-669)"
cat_ids=$(api "$API/projects/$PID/app-templates/" | json '",".join(t["id"] for t in d if t.get("catalog"))')
case ",$cat_ids," in *,valkey,*) ok "the catalog is listed with its flag on ($cat_ids)" ;; *) ko "catalog: '$cat_ids'" ;; esac
# deploy_template <id> <credential>: the app's id; the credential the answer shows once goes to
# "$W/<id>.secret" (0600) and is never printed.
deploy_template() {
  ( umask 077; api -X POST "$API/projects/$PID/app-templates/$1/deploy" -d '{}' > "$W/$1.json"
    [ -z "$2" ] || json '[c["value"] for c in d.get("credentials",[]) if c["name"]=="'"$2"'"][0]' < "$W/$1.json" > "$W/$1.secret" )
  json 'd["apps"][0]["id"]' < "$W/$1.json"
  rm -f "$W/$1.json"
}
no_platform_log_has() {
  local name leak=0
  for name in excalibase-provisioning excalibase-engine-proxy excalibase-studio excalibase-edge excalibase-auth excalibase-graphql; do
    $DOCKER logs "$name" 2>&1 | grep -qFf "$1" && leak=1
  done
  [ -s "$1" ] && [ "$leak" = 0 ]
}
remove_app() {
  api -X DELETE -H 'Prefer: respond-async' "$API/projects/$PID/apps/$1/" -d '{"confirmDeleteDisk":true}' -o /dev/null
  for i in $(seq 60); do
    [ -z "$(api "$API/projects/$PID/apps/" | json '" ".join(a["id"] for a in d if a["id"]=="'"$1"'")')" ] && return 0
    sleep 3
  done
  ko "app $1 was not removed"
}

# Valkey starts as root and steps down to its own user, sandboxed or not.
VID=$(deploy_template valkey VALKEY_URL)
grep -q '^redis://:[A-Za-z0-9]\{32\}@valkey:6379/0$' "$W/valkey.secret" && ok "the deploy shows VALKEY_URL once" || ko "no VALKEY_URL in the deploy answer"
[ "$(wait_deploy "$PID" "$VID")" = succeeded ] && ok "valkey deployed from the catalog" || ko "valkey deploy: $(deploy_failure "$PID" "$VID")"
( umask 077; sed 's|^redis://:\([^@]*\)@.*|\1|' "$W/valkey.secret" > "$W/valkey.pw"; printf 'AUTH %s\r\nPING\r\nQUIT\r\n' "$(cat "$W/valkey.pw")" > "$W/valkey.cmd" )
said=$($DOCKER exec -i "$AC" nc -w 5 valkey 6379 < "$W/valkey.cmd" 2>&1 | tr -d '\r' | tr '\n' ' ')
case "$said" in "+OK +PONG "*) ok "a sibling reaches valkey by its bare name with the generated password" ;; *) ko "valkey by name: ${said:0:200}" ;; esac
said=$(printf 'AUTH $(VALKEY_PASSWORD)\r\nQUIT\r\n' | $DOCKER exec -i "$AC" nc -w 5 valkey 6379 2>&1 | tr -d '\r')
case "$said" in *WRONGPASS*) ok "the arguments were expanded: the variable's name is no password" ;; *) ko "the literal variable name answered: ${said:0:200}" ;; esac
# A real app on musl (Alpine), with egress off: the database and a sibling app by name (EXC-1224).
VC=$(app_container "$VID")
$DOCKER exec "$VC" nc -z -w 3 "$DBHOST" 5432 && ok "a musl app reaches its database by name" || ko "a musl app cannot reach $DBHOST by name"
$DOCKER exec "$VC" nc -z -w 3 web 8080 && ok "a musl app reaches a sibling app by name" || ko "a musl app cannot reach the sibling web by name"
no_platform_log_has "$W/valkey.pw" && ok "the valkey password is in no platform log" || ko "the valkey password leaked into a log (or was empty)"
rm -f "$W/valkey.secret" "$W/valkey.pw" "$W/valkey.cmd"
remove_app "$VID"

# The redis starter runs Valkey: it starts, answers by its bare name and wants its password.
RID=$(deploy_template redis "")
[ "$(wait_deploy "$PID" "$RID")" = succeeded ] && ok "the redis starter deployed" || ko "redis starter deploy: $(deploy_failure "$PID" "$RID")"
said=$(printf 'PING\r\nQUIT\r\n' | $DOCKER exec -i "$AC" nc -w 5 redis 6379 2>&1 | tr -d '\r')
case "$said" in *NOAUTH*) ok "a sibling reaches the redis starter by name, and it wants the password" ;; *) ko "redis starter by name: ${said:0:200}" ;; esac
RC=$(app_container "$RID")
# The starter shows no credential; the generated password is read from its container, never printed.
( umask 077; $DOCKER inspect --format '{{range .Config.Env}}{{println .}}{{end}}' "$RC" | sed -n 's/^REDIS_PASSWORD=//p' > "$W/redis.pw"
  printf 'AUTH %s\r\nPING\r\nQUIT\r\n' "$(cat "$W/redis.pw")" > "$W/redis.cmd" )
grep -q '^[A-Za-z0-9]\{32\}$' "$W/redis.pw" && ok "the redis starter has a generated password" || ko "no generated REDIS_PASSWORD on the redis starter"
said=$($DOCKER exec -i "$AC" nc -w 5 redis 6379 < "$W/redis.cmd" 2>&1 | tr -d '\r' | tr '\n' ' ')
case "$said" in "+OK +PONG "*) ok "a sibling reaches the redis starter with the generated password" ;; *) ko "redis starter with its password: ${said:0:200}" ;; esac
said=$(printf 'AUTH $(REDIS_PASSWORD)\r\nQUIT\r\n' | $DOCKER exec -i "$AC" nc -w 5 redis 6379 2>&1 | tr -d '\r')
case "$said" in *WRONGPASS*) ok "the redis starter's arguments were expanded: the variable's name is no password" ;; *) ko "the literal variable name answered: ${said:0:200}" ;; esac
rm -f "$W/redis.pw" "$W/redis.cmd"
$DOCKER inspect --format '{{.Config.Image}}' "$RC" 2>/dev/null | grep -q 'valkey/valkey@' && ok "the redis starter runs Valkey" || ko "the redis starter's image is not Valkey"
remove_app "$RID"

echo "== apps: the Cloudflare Tunnel connector template (EXC-926)"
# A well-formed token for a tunnel that does not exist: the connector is made and fenced, never connected.
( umask 077; printf '{"a":"%s","t":"%s","s":"%s"}' "$(head -c 16 /dev/urandom | od -An -tx1 | tr -d ' \n')" \
    "$(python3 -c 'import uuid;print(uuid.uuid4())')" "$(head -c 32 /dev/urandom | base64 | tr -d '\n')" | base64 | tr -d '\n' > "$W/tunnel.token"
  printf '{"inputs":{"TUNNEL_TOKEN":"%s"}}' "$(cat "$W/tunnel.token")" > "$W/tunnel.body" )
tcode=$(api -X POST "$API/projects/$PID/app-templates/cloudflare-tunnel/deploy" -d '{}' -o /dev/null -w '%{http_code}')
[ "$tcode" = 400 ] && ok "the connector is refused without its token" || ko "deploy without a token answered $tcode"
api -X POST "$API/projects/$PID/app-templates/cloudflare-tunnel/deploy" --data-binary "@$W/tunnel.body" > "$W/tunnel.json"
TID=$(json 'd["apps"][0]["id"]' < "$W/tunnel.json")
[ -n "$TID" ] && [ "$(json 'len(d.get("credentials") or [])' < "$W/tunnel.json")" = 0 ] && ok "the connector was accepted and shows nothing back" || ko "tunnel deploy: $(head -c 300 "$W/tunnel.json")"
shape=$(api "$API/projects/$PID/apps/$TID/" | json '"%s %s %s" % (d.get("internal"), d.get("egress"), d.get("url") or "-")')
[ "$shape" = "True cloudflare-tunnel -" ] && ok "the connector is internal, fenced and has no URL" || ko "connector shape: $shape"
tc=
for i in $(seq 40); do tc=$($DOCKER ps -a -q --filter "label=excalibase.app=$TID" --filter label=excalibase.component=app | head -1); [ -n "$tc" ] && break; sleep 3; done
published=$([ -n "$tc" ] && $DOCKER inspect "$tc" --format '{{len .HostConfig.PortBindings}} {{.HostConfig.PublishAllPorts}}')
[ "$published" = "0 false" ] && ok "the connector's container publishes no port" || ko "connector container '$tc' publishes: '$published'"
wait_deploy "$PID" "$TID" > /dev/null
no_platform_log_has "$W/tunnel.token" && ok "the tunnel token is in no platform log" || ko "the tunnel token leaked into a log (or was empty)"
rm -f "$W/tunnel.token" "$W/tunnel.body" "$W/tunnel.json"
remove_app "$TID"

echo "== apps: a blue-green deploy keeps the old version warm, and switching back loses no request (EXC-918)"
# bg_spec <body>: a diskless app (blue-green runs two copies, and a disk has one writer) that serves BODY.
bg_spec() {
  cat <<JSON
{"name":"bluegreen","image":"$APP_IMAGE","port":8080,"healthCheckPath":"/","replicas":1,"deployStrategy":"blue-green","standbyMinutes":5,
 "env":[{"name":"BODY","kind":"literal","value":"$1"}],
 "args":["sh","-c","mkdir -p /tmp/www && echo \"\$BODY\" > /tmp/www/index.html && exec httpd -f -p 8080 -h /tmp/www"]}
JSON
}
# bg_loop: one request through the edge every 100 ms while $W/bg.run exists; each answer is "<status> <body>".
bg_loop() {
  local code
  while [ -e "$W/bg.run" ]; do
    code=$(curl -sk --max-time 5 -o "$W/bg.body" -w '%{http_code}' --resolve "$BGHOST:$PORT:127.0.0.1" "https://$BGHOST:$PORT/")
    echo "$code $(tr -d '\n' < "$W/bg.body")" >> "$W/bg.log"
    sleep 0.1
  done
}
# bg_ip <deploy id>: the address of that version's container on the project network.
bg_ip() {
  local id
  id=$($DOCKER ps -q --filter "label=excalibase.deploy=$1" --filter "label=excalibase.app=$BGID" | head -1)
  [ -n "$id" ] && $DOCKER inspect "$id" --format "{{(index .NetworkSettings.Networks \"excalibase-net-$PID\").IPAddress}}"
}
# wait_name_is <deploy id>: from another app on the project network the app's name resolves to that version's container alone.
wait_name_is() {
  local want got i
  want=$(bg_ip "$1")
  # The old copies keep the name for 30 s after a switch (the drain), so poll past it; only the answer section counts, not the DNS server's own address.
  for i in $(seq 30); do
    got=$($DOCKER exec "$AC" nslookup bluegreen 2>/dev/null | awk '/^Name:/ {answers = 1} answers' | grep -oE '([0-9]+\.){3}[0-9]+' | sort -u | tr '\n' ' ')
    [ -n "$want" ] && [ "$got" = "$want " ] && return 0
    sleep 2
  done
  echo "name resolved to '$got', want '$want'"
  return 1
}
BG=$(api -X POST "$API/projects/$PID/apps/" -d "$(bg_spec v1)")
BGID=$(echo "$BG" | json 'd["id"]')
[ -n "$BGID" ] && ok "blue-green app created" || ko "blue-green app create: ${BG:0:300}"
api -X POST "$API/projects/$PID/apps/$BGID/deploy" >/dev/null
[ "$(wait_deploy "$PID" "$BGID")" = succeeded ] && ok "v1 deployed" || ko "v1 deploy: $(deploys "$PID" "$BGID" | head -c 600)"
BGHOST=$(deploys "$PID" "$BGID" | json 'd[0]["spec"]["url"].split("//")[1]' | tr -d '\r')
V1=$(deploys "$PID" "$BGID" | json 'd[0]["id"]')
wait_body "$BGHOST" v1 && ok "v1 answers through the edge" || ko "v1 answered '$body'"
VER=$(api "$API/projects/$PID/apps/$BGID/" | json 'd["version"]')
up=$(api -X PATCH -H "If-Match: $VER" "$API/projects/$PID/apps/$BGID/" -d '{"env":[{"name":"BODY","kind":"literal","value":"v2"}]}' -w ' %{http_code}')
case "$up" in *" 200") ;; *) ko "set v2: ${up:0:300}" ;; esac
: > "$W/bg.log"; touch "$W/bg.run"
bg_loop &
BGLOOP=$!
api -X POST "$API/projects/$PID/apps/$BGID/deploy" >/dev/null
st=$(wait_deploy "$PID" "$BGID" "$V1")
V2=$(deploys "$PID" "$BGID" | json 'd[0]["id"]')
[ "$st" = succeeded ] && wait_body "$BGHOST" v2 && ok "v2 serves after the blue-green deploy" || ko "v2: deploy=$st body='$body'"
strategy=$(deploys "$PID" "$BGID" | json '(lambda s: "%s %s %s" % (s.get("kind"), s.get("phase"), s.get("standbyDeployId", "")))(d[0]["spec"]["report"]["strategy"])')
[ "$strategy" = "blue-green standby $V1" ] && ok "the deploy reports the old version as its standby" || ko "strategy report: '$strategy' (want blue-green standby $V1)"
both=$($DOCKER exec "$AC" nslookup bluegreen 2>/dev/null | awk '/^Name:/ {answers = 1} answers' | grep -oE '([0-9]+\.){3}[0-9]+' | sort -u | wc -l | tr -d ' ')
[ "$both" = 2 ] && ok "right after the switch both versions still answer the name (the old set drains for 30 s)" || echo "info: $both addresses answered the name right after the switch"
msg=$(wait_name_is "$V2") && ok "the app's name on the project network resolves to v2 alone" || ko "while v1 is warm: $msg"
running=$($DOCKER ps -q --filter "label=excalibase.app=$BGID" --filter label=excalibase.component=app | wc -l | tr -d ' ')
[ "$running" = 2 ] && ok "the old container still runs beside the new one" || ko "$running app containers run, want 2"
VER=$(api "$API/projects/$PID/apps/$BGID/" | json 'd["version"]')
sb=$(api -X POST -H "If-Match: $VER" "$API/projects/$PID/apps/$BGID/switch-back" -d "{\"deployId\":\"$V1\"}" -w ' %{http_code}')
case "$sb" in *" 200") ok "switch back accepted" ;; *) ko "switch back: ${sb:0:300}" ;; esac
wait_body "$BGHOST" v1 && ok "v1 answers again after the switch back" || ko "after the switch back: '$body'"
msg=$(wait_name_is "$V1") && ok "after the switch back the app's name resolves to v1 alone" || ko "after the switch back: $msg"
sleep 3
rm -f "$W/bg.run"; wait "$BGLOOP"
total=$(wc -l < "$W/bg.log" | tr -d ' ')
failed=$(grep -vc '^200 ' "$W/bg.log")
[ "${total:-0}" -ge 30 ] && [ "$failed" = 0 ] && ok "no request failed through the deploy and the switch back ($total requests)" || ko "$failed of $total requests failed: $(grep -v '^200 ' "$W/bg.log" | sort | uniq -c | head -5)"
grep -q '^200 v1$' "$W/bg.log" && grep -q '^200 v2$' "$W/bg.log" && ok "the loop saw both versions answer" || ko "the loop saw: $(cut -d' ' -f2- "$W/bg.log" | sort | uniq -c | head -5)"
rm -f "$W/bg.log" "$W/bg.body"
remove_app "$BGID"

echo "== apps: another project cannot reach this one"
# The single host's one organisation is on the Free plan, one project; the operator raises it.
FREE=$(api "$API/admin/tiers/" | json 'json.dumps(dict([t for t in (d if isinstance(d,list) else d.get("tiers")) if t["tier"]=="FREE"][0], maxProjects=2))')
tq=$(api -X PUT "$API/admin/tiers/FREE" -d "$FREE" -w ' %{http_code}')
case "$tq" in *" 200") ;; *) ko "raise the Free plan to two projects: ${tq:0:300}" ;; esac
R2=$(c --max-time 600 -X POST -H "Authorization: Bearer $T" -H 'Content-Type: application/json' "$API/provision/" -d "{\"projectName\":\"other\",\"orgId\":\"$ORG\",\"databaseType\":\"POSTGRESQL\",\"postgresVersion\":\"17\"}")
PID2=$(echo "$R2" | json 'd.get("projectId","")')
for i in $(seq 60); do s2=$(api "$API/provision/$PID2/" | json 'd.get("status")'); case "$s2" in ACTIVE|FAILED) break;; esac; sleep 3; done
B=$(api -X POST "$API/projects/$PID2/apps/" -d "$(app_spec probe other)")
BID=$(echo "$B" | json 'd["id"]')
api -X POST "$API/projects/$PID2/apps/$BID/deploy" >/dev/null
[ "$(wait_deploy "$PID2" "$BID")" = succeeded ] && ok "project B's app running" || ko "project B's app: ${B:0:200} $(deploys "$PID2" "$BID" | head -c 300)"
BC=$(app_container "$BID")
AIP=$($DOCKER inspect "$AC" --format '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}')
DBIP=$($DOCKER inspect "$DBHOST" --format "{{(index .NetworkSettings.Networks \"excalibase-net-$PID\").IPAddress}}")
reached=
$DOCKER exec "$BC" wget -q -T 3 -O /dev/null "http://$AC:8080/" 2>/dev/null && reached="$reached A-by-name"
$DOCKER exec "$BC" wget -q -T 3 -O /dev/null "http://$AIP:8080/" 2>/dev/null && reached="$reached A-by-address"
$DOCKER exec "$BC" nc -z -w 3 "$DBHOST" 5432 2>/dev/null && reached="$reached DB-by-name"
[ -n "$DBIP" ] && $DOCKER exec "$BC" nc -z -w 3 "$DBIP" 5432 2>/dev/null && reached="$reached DB-by-address"
[ -z "$reached" ] && ok "project B reaches neither A's app nor A's database ($AIP, $DBIP)" || ko "project B reached:$reached"

echo "== apps: pause, resume, delete"
# As Studio does: the lifecycle answers 202 at once and the page follows the app.
api -X POST -H 'Prefer: respond-async' "$API/projects/$PID/apps/$AID/pause" -o /dev/null
pcode=
for i in $(seq 60); do
  pcode=$(curl -sk -o /dev/null -w '%{http_code}' --max-time 10 --resolve "$HOST:$PORT:127.0.0.1" "https://$HOST:$PORT/")
  [ "$pcode" = 503 ] && [ -z "$(app_container "$AID")" ] && break; sleep 2
done
[ "$pcode" = 503 ] && [ -z "$(app_container "$AID")" ] && ok "paused: stopped, and the host answers 503" || ko "paused: host answered $pcode, running: $(app_container "$AID")"
api -X POST -H 'Prefer: respond-async' "$API/projects/$PID/apps/$AID/resume" -o /dev/null
body=""
for i in $(seq 40); do body=$(open_app "$HOST"); [ "$body" = one ] && break; sleep 3; done
[ "$body" = one ] && ok "resumed: 'one' again" || ko "after resume: '$body'"
del=$(api -X DELETE -H 'Prefer: respond-async' "$API/projects/$PID/apps/$AID/" -d '{"confirmDeleteDisk":true}' -w ' %{http_code}')
case "$del" in *" 202") ;; *) ko "delete: ${del:0:200}" ;; esac
for i in $(seq 90); do [ -z "$($DOCKER ps -a -q --filter "label=excalibase.app=$AID")$($DOCKER volume ls -q --filter "label=excalibase.app=$AID")" ] && break; sleep 2; done
left="$($DOCKER ps -a -q --filter "label=excalibase.app=$AID") $($DOCKER volume ls -q --filter "label=excalibase.app=$AID")"
[ -z "${left// /}" ] && ok "deleted: no container or disk left" || ko "left after delete: $left"
[ "$(curl -sk -o /dev/null -w '%{http_code}' --max-time 10 --resolve "$HOST:$PORT:127.0.0.1" "https://$HOST:$PORT/")" != 200 ] && ok "the deleted app's host no longer serves" || ko "deleted app still served"
