# Sourced by boot-smoke.sh with REQUEST_METRICS=1 (EXC-673): a project's GraphQL,
# REST and auth calls appear in its own request charts and not another's; a
# slow statement shows in its own slow queries and not another's; tenant
# containers cannot reach the counters. Needs T, PID, TC, ORG, SLUG, KEY, PORT,
# DOCKER, c, ok, ko.
echo "== request charts and slow queries"
rapi() { c -H "Authorization: Bearer $T" "https://studio.localhost:$PORT/api$1"; }
sql() { c -X POST -H "Authorization: Bearer $T" -H 'Content-Type: application/json' "https://studio.localhost:$PORT/api/schema/$1/query" -d "{\"query\":\"$2\"}" -o /dev/null -w '%{http_code}'; }

R=$(c --max-time 600 -X POST -H "Authorization: Bearer $T" -H 'Content-Type: application/json' https://studio.localhost:$PORT/api/provision/ -d "{\"projectName\":\"quiet\",\"orgId\":\"$ORG\",\"databaseType\":\"POSTGRESQL\",\"postgresVersion\":\"17\"}")
QPID=$(echo "$R" | python3 -c 'import json,sys;print(json.load(sys.stdin).get("projectId",""))' 2>/dev/null)
qst=
for i in $(seq 60); do qst=$(rapi /provision/$QPID/ | python3 -c 'import json,sys;print(json.load(sys.stdin).get("status"))' 2>/dev/null); case "$qst" in ACTIVE|FAILED) break;; esac; sleep 3; done
[ "$qst" = ACTIVE ] && ok "second project ACTIVE" || ko "second project: $qst ${R:0:200}"

# Slow queries: both projects were created with statistics on.
SQ=$(rapi "/provision/$PID/slow-queries/?sort=total")
case "$SQ" in *'"enabled":true'*) ok "a new project keeps statement statistics" ;; *) ko "slow queries off: ${SQ:0:300}" ;; esac
[ "$(sql "$PID" "SELECT pg_sleep(0.3) AS exc673_shop_marker")" = 200 ] && [ "$(sql "$QPID" "SELECT 1 AS exc673_quiet_marker")" = 200 ] \
  && ok "statements run in both projects" || ko "statements refused"
SQ=$(rapi "/provision/$PID/slow-queries/?sort=mean")
QQ=$(rapi "/provision/$QPID/slow-queries/?sort=mean")
case "$SQ" in *exc673_shop_marker*) case "$SQ" in *exc673_quiet_marker*) ko "a project sees another's statement" ;; *) ok "the slow statement shows in its own project" ;; esac ;; *) ko "own statement missing: ${SQ:0:400}" ;; esac
case "$QQ" in *exc673_shop_marker*) ko "the other project sees the slow statement" ;; *exc673_quiet_marker*) ok "the other project sees only its own statements" ;; *) ko "other project's statements: ${QQ:0:400}" ;; esac
EN=$(c -o /dev/null -w '%{http_code}' -X POST -H "Authorization: Bearer $T" "https://studio.localhost:$PORT/api/provision/$QPID/slow-queries/enable")
[ "$EN" = 202 ] && ok "turning statistics on again is accepted (no second restart)" || ko "enable answered $EN"

# Requests: traffic for the first project only, then its charts and the other's.
# The first scrape after provisioning starts only sets the baseline, so calls
# keep coming until a sample has counted each family.
calls() {
  AT3=$(c -X POST -H 'Content-Type: application/json' https://api.localhost:$PORT/auth/$SLUG/$PID/token -d "{\"grant_type\":\"api_key\",\"api_key\":\"$KEY\"}" | python3 -c 'import json,sys;print(json.load(sys.stdin).get("accessToken",""))' 2>/dev/null)
  c -o /dev/null -X POST -H "Authorization: Bearer $AT3" -H 'Content-Type: application/json' https://api.localhost:$PORT/$PID/graphql -d '{"query":"{ publicNotes { id } }"}'
  c -o /dev/null -H "Authorization: Bearer $AT3" https://api.localhost:$PORT/$PID/api/v1/notes
}
totals() { python3 -c "import json,sys
d=json.load(sys.stdin)
print(' '.join(f\"{t['family']}={t['requests']}\" for t in d.get('totals') or [] if t['requests']))" 2>/dev/null; }
RC=
for i in $(seq 40); do
  calls
  RC=$(rapi "/provision/$PID/requests?range=1h" | totals)
  case "$RC" in *graphql=*rest=*auth=*) break ;; esac
  sleep 6
done
case "$RC" in *graphql=*rest=*auth=*) ok "the project's charts count its calls ($RC)" ;; *) ko "request charts: '$RC'" ;; esac
QC=$(rapi "/provision/$QPID/requests?range=1h" | totals)
[ -z "$QC" ] && ok "the other project's charts show none of them" || ko "the other project's charts: $QC"

# The counters bind the metrics network alone. Since the tenants fence (EXC-683) a tenant cannot open any connection to
# graphql or auth, so that proves nothing about where the counters listen: ask from the provisioning container, which
# the fence lets through to the tenants network, whether the counter ports answer there, with the API port as control.
gt=$($DOCKER inspect excalibase-graphql --format '{{(index .NetworkSettings.Networks "excalibase-tenants").IPAddress}}' 2>/dev/null)
at=$($DOCKER inspect excalibase-auth --format '{{(index .NetworkSettings.Networks "excalibase-tenants").IPAddress}}' 2>/dev/null)
# open: the port answered, even with an HTTP error; closed: refused, unreachable or no answer in time.
member_reach() {
  out=$($DOCKER exec excalibase-provisioning wget -q -T 3 -O /dev/null "http://$1:$2/" 2>&1) && return 0
  case "$out" in *refused* | *timed\ out* | *unreachable* | *"can't connect"* | *"bad address"*) return 1 ;; *) return 0 ;; esac
}
if [ -n "$gt" ] && [ -n "$at" ] && member_reach "$gt" 10000; then
  ok "(control) provisioning, a member of the tenants network, reaches graphql's API port"
else
  ko "the probe from provisioning does not reach graphql's API port at '$gt' (tenants addresses '$gt' '$at')"
fi
reached=
for target in "$gt:9464" "$at:9465"; do
  ! member_reach "${target%:*}" "${target##*:}" || reached="$reached $target"
done
[ -n "$gt" ] && [ -n "$at" ] && [ -z "$reached" ] && ok "the request counters do not listen on the tenants network" || ko "counters answer on the tenants network:$reached"
# And from a tenant, the counters' own addresses on the metrics network, which no tenant shares.
gip=$($DOCKER inspect excalibase-graphql --format '{{(index .NetworkSettings.Networks "excalibase-metrics").IPAddress}}' 2>/dev/null)
aip=$($DOCKER inspect excalibase-auth --format '{{(index .NetworkSettings.Networks "excalibase-metrics").IPAddress}}' 2>/dev/null)
treached=
for target in "$gip:9464" "$aip:9465" graphql-metrics:9464 auth-metrics:9465; do
  host=${target%:*}; port=${target##*:}
  [ -n "$host" ] || continue
  if $DOCKER exec "$TC" timeout 3 bash -c "exec 3<>/dev/tcp/$host/$port" >/dev/null 2>&1; then treached="$treached $target"; fi
done
[ -n "$gip" ] && [ -n "$aip" ] && [ -z "$treached" ] && ok "a tenant container cannot reach the request counters on the metrics network" || ko "counters reached from a tenant:$treached (metrics ips '$gip' '$aip')"
# The tenant side: the lookup works and the fence refuses (a tenant starts no connection to a platform container).
$DOCKER exec "$TC" getent hosts excalibase-graphql >/dev/null 2>&1 || ko "a tenant container cannot resolve excalibase-graphql, so the check below proves nothing"
$DOCKER exec "$TC" timeout 3 bash -c "exec 3<>/dev/tcp/127.0.0.1/5432" >/dev/null 2>&1 \
  && ok "(control) the same probe connects from the tenant container to its own database" || ko "the probe itself does not work from the tenant container"
$DOCKER exec "$TC" timeout 3 bash -c "exec 3<>/dev/tcp/excalibase-graphql/10000" >/dev/null 2>&1 \
  && ko "a tenant container reached graphql's API port across the tenants network" || ok "a tenant container cannot open a connection to graphql's API port (the tenants fence)"
