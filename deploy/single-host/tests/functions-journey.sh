# Sourced by boot-smoke.sh when FUNCTIONS=1 (EXC-965, needs APPS=1 under gVisor): a project's edge function
# runs in its own runtime container on this host. A function is deployed through the real engine and runsc,
# called, and the runtime is shown to run under runsc, off the tenant network, with no capabilities.
# This journey never skips: with no runsc on the engine it fails.
# Needs from boot-smoke.sh: c ok ko DOCKER PORT T PID.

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
