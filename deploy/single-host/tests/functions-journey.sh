# Sourced by boot-smoke.sh when FUNCTIONS=1 (EXC-965, needs APPS=1 under gVisor): a project's edge function
# runs in its own runtime container on this host. A function is deployed through the real engine and runsc,
# called, and the runtime is shown to run under runsc, off the tenant network, with no capabilities.
# This journey never skips: with no runsc on the engine it fails. Its last step turns egress on for a moment and
# shows the host firewall holding the runtime to its allowlist's ports.
# Needs from boot-smoke.sh: c ok ko status mirror_ref DOCKER COMPOSE P W PORT T PID.

FN_API=https://studio.localhost:$PORT/api
fn_json() { python3 -c "import json,sys;d=json.load(sys.stdin);print($1)" 2>/dev/null; }
fn_api() { c --max-time 300 -H "Authorization: Bearer $T" -H 'Content-Type: application/json' "$@"; }

echo "== functions: a project's runtime runs under gVisor"
if $DOCKER info 2>/dev/null | grep -q runsc; then ok "the engine has runsc"; else ko "the engine has no runsc: this journey never skips"; fi

FN_BODY='{"id":"hello","name":"hello","files":[{"path":"index.ts","content":"export default () => new Response(\"hello from runsc\");"}]}'
FN_OUT=$(fn_api -X POST "$FN_API/projects/$PID/functions/" -d "$FN_BODY" -w ' %{http_code}')
case "$FN_OUT" in *" 200"|*" 201") ok "function deployed" ;; *) ko "function deploy: ${FN_OUT:0:400}" ;; esac

FN_ANSWER=
for i in $(seq 30); do
  FN_ANSWER=$(fn_api -X POST "$FN_API/projects/$PID/functions/hello/invoke" -d '{}')
  case "$FN_ANSWER" in *"hello from runsc"*) break ;; esac
  sleep 2
done
case "$FN_ANSWER" in *"hello from runsc"*) ok "the function answers through its runtime" ;; *) ko "function answered: ${FN_ANSWER:0:300}" ;; esac

FN_BOX=$($DOCKER ps --filter label=excalibase.component=function-runtime --format '{{.Names}}' | head -1)
if [ -z "$FN_BOX" ]; then
  ko "no function runtime container is running"
else
  [ "$($DOCKER inspect "$FN_BOX" --format '{{.HostConfig.Runtime}}')" = runsc ] && ok "the runtime runs under runsc" || ko "runtime is $($DOCKER inspect "$FN_BOX" --format '{{.HostConfig.Runtime}}')"
  [ "$($DOCKER inspect "$FN_BOX" --format '{{.HostConfig.CapDrop}}')" = "[ALL]" ] && ok "every capability is dropped" || ko "capabilities: $($DOCKER inspect "$FN_BOX" --format '{{.HostConfig.CapDrop}}')"
  FN_NETS=$($DOCKER inspect "$FN_BOX" --format '{{range $name, $_ := .NetworkSettings.Networks}}{{$name}} {{end}}')
  case "$FN_NETS" in "excalibase-net-fn-"*" ") ok "the runtime is on its own network only" ;; *) ko "networks: $FN_NETS" ;; esac
  FN_INTERNAL=$($DOCKER network inspect ${FN_NETS%% *} --format '{{.Internal}}')
  [ "$FN_INTERNAL" = true ] && ok "its network has no route off the host" || ko "network internal=$FN_INTERNAL"
  # The secret is not on the command line or in the image's own environment listing the tenant sees.
  case "$($DOCKER logs "$FN_BOX" 2>&1)" in *"$DENO_RUNTIME_SECRET"*) ko "the runtime's secret is in its log" ;; *) ok "the runtime's secret is in no log" ;; esac
fi

echo "== functions: outbound held to the allowlist's ports (EXC-965)"
# The firewall, not the function's own permissions, holds a runtime to its allowlist's TCP ports. Egress is on for
# this step alone: provisioning is recreated with APP_EGRESS=internet, and put back after.
FN_TARGET=1.1.1.1
# The install's own line, put back as it was (or left out, as it was) once the step is done.
FN_EGRESS_LINE=$(grep '^APP_EGRESS=' "$W/.env" || true)
fn_egress() {
  sed -i '/^APP_EGRESS=/d' "$W/.env"
  [ -z "$1" ] || echo "$1" >> "$W/.env"
  timeout 600 $COMPOSE $P up -d provisioning >/dev/null 2>&1 || ko "provisioning did not come back with '$1'"
  for i in $(seq 60); do [ "$(status)" = open ] && break; sleep 2; done
  [ "$(status)" = open ] && ok "provisioning is back with '$1'" || ko "with '$1' the vault is $(status)"
}
fn_egress APP_EGRESS=internet
FN_SET=$(fn_api -X PUT "$FN_API/projects/$PID/functions/egress" -d "{\"allowedHosts\":[\"$FN_TARGET:443\"]}" -w ' %{http_code}')
case "$FN_SET" in *" 200") ok "the allowlist names $FN_TARGET:443" ;; *) ko "set the allowlist: ${FN_SET:0:300}" ;; esac
FN_FETCH='{"id":"reach","name":"reach","files":[{"path":"index.ts","content":"export default async () => { try { const r = await fetch(\"https://'$FN_TARGET'/\", { redirect: \"manual\" }); return new Response(\"reached \" + r.status); } catch (e) { return new Response(\"refused \" + e); } };"}]}'
FN_OUT=$(fn_api -X POST "$FN_API/projects/$PID/functions/" -d "$FN_FETCH" -w ' %{http_code}')
case "$FN_OUT" in *" 200"|*" 201") ok "a fetching function deployed" ;; *) ko "deploy the fetching function: ${FN_OUT:0:400}" ;; esac
# The function calls the allowlisted host alone: it does not follow the redirect to one.one.one.one, a host it was not given.
# The proxy writes the runtime's ports within seconds and the firewall reads them at its next tick; until then nothing passes.
FN_REACHED=
for i in $(seq 30); do
  FN_REACHED=$(fn_api -X POST "$FN_API/projects/$PID/functions/reach/invoke" -d '{}')
  case "$FN_REACHED" in *"reached "*) break ;; esac
  sleep 2
done
case "$FN_REACHED" in *"reached "*) ok "the function reaches $FN_TARGET:443 on its allowlist" ;; *) ko "the function on its allowed port: ${FN_REACHED:0:300}" ;; esac
FN_BOX=$($DOCKER ps --filter label=excalibase.component=function-runtime --format '{{.Names}}' | head -1)
FN_NET=$($DOCKER inspect "$FN_BOX" --format '{{range $name, $_ := .NetworkSettings.Networks}}{{$name}}{{end}}' 2>/dev/null)
[ "$($DOCKER network inspect "$FN_NET" --format '{{.Internal}}' 2>/dev/null)" = false ] && ok "with an allowlist its network has a route" || ko "network $FN_NET is not routed"
case "$($DOCKER network inspect "$FN_NET" --format '{{index .Options "com.docker.network.bridge.name"}}' 2>/dev/null)" in
  exnetz?????????) ok "its bridge is under the firewall's function wildcard" ;;
  *) ko "its bridge: $($DOCKER network inspect "$FN_NET" --format '{{json .Options}}' 2>/dev/null)" ;;
esac
# A plain probe on the same network, with no permissions of the function's own to stop it: only the firewall can.
FN_PROBE='import socket,sys
for spec in sys.argv[1:]:
    name,host,port=spec.split("=")
    s=socket.socket();s.settimeout(5)
    try: s.connect((host,int(port)));r="OPEN"
    except socket.timeout: r="dropped"
    except OSError as e: r="refused" if e.errno==111 else "unreachable"
    finally: s.close()
    print(name,r,flush=True)'
FN_PROBE_IMAGE=$(mirror_ref docker.io/library/python:3.12-alpine)
# The control: from Docker's default bridge, outside the fence, the other port answers, so its drop below means something.
FN_CONTROL=$($DOCKER run --rm "$FN_PROBE_IMAGE" python -c "$FN_PROBE" other-port=$FN_TARGET=80 2>&1)
case "$FN_CONTROL" in *"other-port OPEN"*) ok "control: $FN_TARGET:80 answers from outside the function bridge" ;; *) ko "control: $FN_TARGET:80 from outside: $FN_CONTROL (the drop below proves nothing)" ;; esac
FN_PORTS=$($DOCKER run --rm --network "$FN_NET" "$FN_PROBE_IMAGE" python -c "$FN_PROBE" \
  allowed=$FN_TARGET=443 other-port=$FN_TARGET=80 2>&1)
case "$FN_PORTS" in *"allowed OPEN"*) ok "from its network $FN_TARGET:443 opens" ;; *) ko "from its network, the allowed port: $FN_PORTS" ;; esac
case "$FN_PORTS" in *"other-port dropped"*) ok "from its network $FN_TARGET:80, the same host on another port, is dropped" ;; *) ko "from its network, another port: $FN_PORTS" ;; esac
fn_api -X PUT "$FN_API/projects/$PID/functions/egress" -d '{"allowedHosts":[]}' >/dev/null
fn_egress "$FN_EGRESS_LINE"
# With the allowlist gone and egress back as installed, the runtime's network has no route again.
fn_api -X POST "$FN_API/projects/$PID/functions/hello/invoke" -d '{}' >/dev/null
FN_NET=$($DOCKER ps --filter label=excalibase.component=function-runtime --format '{{.Networks}}' | head -1)
[ "$($DOCKER network inspect "$FN_NET" --format '{{.Internal}}' 2>/dev/null)" = true ] && ok "afterwards its network has no route off the host" \
  || ko "afterwards network $FN_NET internal=$($DOCKER network inspect "$FN_NET" --format '{{.Internal}}' 2>&1)"
