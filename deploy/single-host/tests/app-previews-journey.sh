# Sourced by app-builds-journey.sh, before it deletes its app (EXC-660 phase 7). With FEATURE_APPPREVIEWS on, a pull
# request of the connected repository gets a preview of the app: a container of its own on a network of its own, apart
# from the project's database and apps, at its own link with noindex. Closing the pull request removes it all.
# Uses: api c json ok ko T PID PORT DOCKER W SITE_FAKES SITE_WEBHOOK_SECRET AB BUILT open_app app_container.

echo "== a preview of an app's pull request on a single host"
pv_mode=$(api -X PUT "$AB/$BUILT/previews/mode" -d '{"mode":"pull-requests"}' -w ' %{http_code}')
case "$pv_mode" in *" 200") ok "previews switched to pull requests" ;; *) ko "app preview mode: ${pv_mode:0:300}" ;; esac

# The site previews journey deleted the feature branch on the host to end its preview; the pull request's head is that
# commit, so the branch is made again at it (the commit is still in the repository) before the fake answers for the pull request.
PV_SHA=${PSHA:-$($DOCKER exec "$SITE_FAKES" wget -qO- http://127.0.0.1:8080/_sha | json 'd["preview"]')}
[ -n "$PV_SHA" ] && [ "$PV_SHA" != None ] && $DOCKER exec "$SITE_FAKES" git -C /repos/acme/site.git branch -f feat/preview "$PV_SHA" >/dev/null 2>&1
[ "$($DOCKER exec "$SITE_FAKES" wget -qO- http://127.0.0.1:8080/_sha | json 'd["preview"]')" = "$PV_SHA" ] && ok "the pull request's head commit is on the host" || ko "the feature branch is not at $PV_SHA on the host"
send_pull_request() { # action
  local body sig
  body=$(printf '{"action":"%s","number":7,"installation":{"id":4242},"repository":{"id":777,"full_name":"acme/site"},"pull_request":{"number":7,"state":"open","title":"preview change","head":{"sha":"%s","ref":"feat/preview","repo":{"id":777}},"base":{"repo":{"id":777}}}}' "$1" "$PV_SHA")
  sig=$(printf '%s' "$body" | openssl dgst -sha256 -hmac "$SITE_WEBHOOK_SECRET" | sed 's/^.* //')
  c -o /dev/null -w '%{http_code}' -X POST "https://studio.localhost:$PORT/api/sites/github/webhook" -H 'Content-Type: application/json' \
    -H 'X-GitHub-Event: pull_request' -H "X-GitHub-Delivery: smoke-pr-$1-$(date +%s)" -H "X-Hub-Signature-256: sha256=$sig" --data-binary "$body"
}
[ "$(send_pull_request opened)" = 202 ] && ok "signed pull request accepted" || ko "pull request webhook not accepted"

pvst=; PVHOST=; PVAPP=
for _ in $(seq 120); do
  PVL=$(api "$AB/$BUILT/previews")
  pvst=$(echo "$PVL" | json '(d.get("previews") or [{}])[0].get("status","")')
  PVHOST=$(echo "$PVL" | json '(d.get("previews") or [{}])[0].get("hostname","")' | tr -d '\r')
  PVID=$(echo "$PVL" | json '(d.get("previews") or [{}])[0].get("id","")')
  case "$pvst" in READY|FAILED) break ;; esac
  sleep 3
done
[ "$pvst" = READY ] && ok "the preview is ready" || ko "preview $pvst: ${PVL:0:600}"
PVAPP="pv-$PVID"
case "$PVHOST" in pv-*"$(echo "$PID" | sed 's/^proj-//')."*) ok "the preview has a host of its own" ;; *) ko "preview host '$PVHOST'" ;; esac

# READY is the build's: the deploy it queued runs on after it, so the container is waited for.
pvc=
for _ in $(seq 60); do pvc=$(app_container "$PVAPP"); [ -n "$pvc" ] && break; sleep 3; done
if [ -z "$pvc" ]; then
  ko "no container for the preview app $PVAPP; containers: $($DOCKER ps -a --format '{{.Names}} {{.Status}}' --filter "label=excalibase.project=$PID" | tr '\n' ';')"
  $COMPOSE $P logs --tail 200 provisioning 2>&1 | grep -i "preview\|apply app\|deploy" | tail -20
fi

# Its own container, on a network of its own: the project's database and apps are not on it.
pvnets=$($DOCKER inspect "$pvc" --format '{{range $n, $_ := .NetworkSettings.Networks}}{{$n}} {{end}}' 2>/dev/null | xargs)
bnets=$($DOCKER inspect "$(app_container "$BUILT")" --format '{{range $n, $_ := .NetworkSettings.Networks}}{{$n}} {{end}}' 2>/dev/null | xargs)
case "$pvnets" in *"net-pv-$PID") [ "$pvnets" = "${pvnets##* }" ] && ok "the preview runs on its own network alone ($pvnets)" || ko "preview networks: $pvnets" ;; *) ko "preview networks: '$pvnets'" ;; esac
[ -n "$bnets" ] && [ "$pvnets" != "$bnets" ] && ok "the preview's network is not the app's ($bnets)" || ko "preview and app share networks: '$pvnets' / '$bnets'"
members=$($DOCKER network inspect "${pvnets%% *}" --format '{{range .Containers}}{{.Name}} {{end}}' 2>/dev/null)
echo "$members" | grep -q postgres && ko "the project's database is on the preview's network: $members" || ok "the project's database is not on the preview's network"
echo "$members" | grep -q "$(app_container "$BUILT")" && ko "the project's app is on the preview's network: $members" || ok "the project's app is not on the preview's network"
echo "$members" | grep -q edge && ok "the edge is on the preview's network" || ko "the edge is not on the preview's network: $members"

# Served at its link, never indexed.
pvbody=; for _ in $(seq 20); do pvbody=$(open_app "$PVHOST"); [ -n "$pvbody" ] && break; sleep 2; done
[ "$pvbody" = "built from git on a single host" ] && ok "the preview answers at $PVHOST" || ko "the preview at '$PVHOST' answered '${pvbody:0:200}'"
robots=$(curl -skI --max-time 10 --resolve "$PVHOST:$PORT:127.0.0.1" "https://$PVHOST:$PORT/" | tr -d '\r' | grep -i '^x-robots-tag' )
case "$robots" in *"noindex, nofollow"*) ok "the preview says noindex" ;; *) ko "preview robots header '$robots'" ;; esac
appbots=$(curl -skI --max-time 10 --resolve "$BHOST:$PORT:127.0.0.1" "https://$BHOST:$PORT/" | tr -d '\r' | grep -ic '^x-robots-tag')
[ "$appbots" = 0 ] && ok "the app's own host carries no noindex" || ko "the app's host carries x-robots-tag"

# The pull request closes: container, network and link go.
$DOCKER exec "$SITE_FAKES" wget -qO- http://127.0.0.1:8080/_close_pr/7 >/dev/null
[ "$(send_pull_request closed)" = 202 ] && ok "signed pull request close accepted" || ko "close not accepted"
left=1
for _ in $(seq 60); do
  left=$(api "$AB/$BUILT/previews" | json 'len(d.get("previews") or [])')
  [ "$left" = 0 ] && break
  sleep 3
done
[ "$left" = 0 ] && ok "the preview is gone with its pull request" || ko "$left previews left after the pull request closed"
[ -z "$(app_container "$PVAPP")" ] && ok "the preview's container is gone" || ko "the preview's container is left"
$DOCKER network inspect "${pvnets%% *}" >/dev/null 2>&1 && ko "the preview's network is left" || ok "the preview's network is gone"
pvgone=$(curl -sk -o /dev/null -w '%{http_code}' --max-time 10 --resolve "$PVHOST:$PORT:127.0.0.1" "https://$PVHOST:$PORT/")
case "$pvgone" in 200) ko "the removed preview still answers" ;; *) ok "the removed preview's link no longer serves ($pvgone)" ;; esac
