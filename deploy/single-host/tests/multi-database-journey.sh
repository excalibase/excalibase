# Sourced by boot-smoke.sh after apps-journey.sh when APPS=1 and MULTI_DATABASE=1 (EXC-946): a second
# database in project A's container. A's app reaches it by name with its own login; project B's app does
# not; the database reaches neither B nor the metadata service; a name two databases share is refused;
# it is backed up and restored in place on its own; deleting it takes it off A's network.
# Needs from boot-smoke.sh: c ok ko DOCKER T W mirror_ref; from apps-journey.sh: API api json app_spec
# wait_deploy deploys app_container remove_app PID PID2 BC DBHOST.

MDB_PSQL_IMAGE=$(mirror_ref docker.io/library/postgres:17-alpine@sha256:f9cf3e1f0066f0eb0c48707d864f0ac5941e9ff454a072077d97a4d278d07d73)
mdb_wait() {
  local st='' i
  for i in $(seq 120); do
    st=$(api "$API/provision/$1/" | json 'd.get("status","")+" "+(d.get("failureReason") or "")')
    case "$st" in "$2 "*|FAILED*) break ;; esac
    sleep 3
  done
  echo "$st"
}
mdb_networks() { $DOCKER inspect "$1" --format '{{range $k,$v := .NetworkSettings.Networks}}{{$k}} {{end}}' 2>/dev/null | tr ' ' '\n' | sort | tr '\n' ' '; }
mdb_ip() { $DOCKER inspect "$1" --format "{{(index .NetworkSettings.Networks \"$2\").IPAddress}}" 2>/dev/null; }
# project_networks <container>: the project networks (excalibase-net-*) the container is on.
project_networks() { mdb_networks "$1" | tr ' ' '\n' | grep '^excalibase-net-' | tr '\n' ' '; }
# mdb_on_network <container> <network> <seconds>: waits for the reconcile to put a recreated database back.
mdb_on_network() {
  local i
  for i in $(seq "$3"); do case " $(mdb_networks "$1") " in *" $2 "*) return 0 ;; esac; sleep 1; done
  return 1
}
# mdb_as_app <sql>: psql with the app's own DATABASE_URL, on A's network, as the app connects.
mdb_as_app() {
  $DOCKER run -q --rm --network "excalibase-net-$PID" --env-file "$W/mdb-app.env" "$MDB_PSQL_IMAGE" \
    sh -c 'psql "$DATABASE_URL" -q -v ON_ERROR_STOP=1 -tAc "$0"' "$1" 2>&1
}
# mdb_from <container> <host> <port>: a TCP connect from inside the container's network namespace.
mdb_from() { $DOCKER run --rm --network "container:$1" "$APP_IMAGE" nc -z -w 3 "$2" "$3" >/dev/null 2>&1; }
mdb_add() {
  api -X POST "$API/projects/$PRJ/databases" -d "{\"databaseType\":\"POSTGRESQL\",\"postgresVersion\":\"17\",\"databaseName\":\"$1\"}" | json 'd.get("projectId","")'
}
mdb_delete() {
  api -X PATCH "$API/provision/$1/deletion-protection" -d '{"enabled":false}' -o /dev/null
  api -X DELETE "$API/provision/$1/" -d '{"confirmDeleteBackups":true}' -o /dev/null
  mdb_wait "$1" PENDING_DELETION >/dev/null
  $DOCKER exec excalibase-postgres psql -qU excalibase -d excalibase_platform \
    -c "UPDATE database_instances SET deletion_due_at = now() - interval '1 minute' WHERE project_id = '$1'" >/dev/null
  local i
  for i in $(seq 110); do [ -z "$($DOCKER ps -aq --filter name="excalibase-$1-postgres")" ] && return 0; sleep 10; done
  return 1
}

echo "== multi-database: a second database in project A"
FREE=$(api "$API/admin/tiers/" | json 'json.dumps(dict([t for t in (d if isinstance(d,list) else d.get("tiers")) if t["tier"]=="FREE"][0], maxProjects=4))')
api -X PUT "$API/admin/tiers/FREE" -d "$FREE" -o /dev/null
PRJ=$(api "$API/projects" | json '[p["id"] for p in d if any(s["id"]=="'"$PID"'" for s in p.get("services") or [])][0]')
case "$PRJ" in prj-*) ok "project A is container $PRJ" ;; *) ko "no container holds $PID: '$PRJ'" ;; esac
DB2=$(mdb_add orders)
st=$(mdb_wait "$DB2" ACTIVE)
case "$st" in ACTIVE*) ok "second database $DB2 ACTIVE in $PRJ" ;; *) ko "second database: '$DB2' $st" ;; esac
DB2C=excalibase-$DB2-postgres
case " $(mdb_networks "$DB2C") " in
  *" excalibase-tenants "*) [ -z "$(project_networks "$DB2C")" ] && ok "the second database starts on the tenant bridge and no project network" || ko "second database networks: $(mdb_networks "$DB2C")" ;;
  *) ko "the second database is not on the tenant bridge: $(mdb_networks "$DB2C")" ;;
esac

echo "== multi-database: A's app reaches it by name with its own login"
M=$(api -X POST "$API/projects/$PID/apps/" -d "$(app_spec orders-reader mdb)")
MID=$(echo "$M" | json 'd["id"]')
VER=$(api "$API/projects/$PID/apps/$MID/" | json 'd["version"]')
ORDERS_REF='{"name":"DATABASE_URL","kind":"reference","reference":{"sourceKind":"database","sourceName":"orders","variable":"DATABASE_URL"}}'
api -X PATCH -H "If-Match: $VER" "$API/projects/$PID/apps/$MID/" -d '{"env":[{"name":"BODY","kind":"literal","value":"mdb"},'"$ORDERS_REF"']}' -o /dev/null
api -X POST "$API/projects/$PID/apps/$MID/deploy" >/dev/null
[ "$(wait_deploy "$PID" "$MID")" = succeeded ] && ok "A's app deployed with the second database's DATABASE_URL" || ko "deploy: $(deploys "$PID" "$MID" | head -c 400)"
MC=$(app_container "$MID")
[ "$(project_networks "$DB2C")" = "excalibase-net-$PID " ] && ok "the second database joined A's network and no other project's" || ko "second database networks: $(mdb_networks "$DB2C")"
$DOCKER exec "$MC" nc -z -w 3 "$DB2C" 5432 && ok "A's app reaches the second database by name" || ko "A's app cannot reach $DB2C"
( umask 077; $DOCKER inspect "$MC" --format '{{range .Config.Env}}{{println .}}{{end}}' | grep '^DATABASE_URL=' > "$W/mdb-app.env" )
grep -q "@$DB2C:" "$W/mdb-app.env" && ok "DATABASE_URL names the second database's host" || ko "DATABASE_URL does not name $DB2C"
grep -q '^DATABASE_URL=postgresql://postgres:' "$W/mdb-app.env" && ko "DATABASE_URL carries the postgres superuser" || ok "DATABASE_URL is not the superuser"
out=$(mdb_as_app "SELECT current_database() || ' ' || (SELECT rolsuper FROM pg_roles WHERE rolname = current_user)")
[ "$out" = "orders f" ] && ok "the app's login opens the second database, and is no superuser" || ko "as the app: ${out:0:300}"
sed "s#@$DB2C:#@$DBHOST:#" "$W/mdb-app.env" > "$W/mdb-first.env"
out=$($DOCKER run -q --rm --network "excalibase-net-$PID" --env-file "$W/mdb-first.env" "$MDB_PSQL_IMAGE" sh -c 'psql "$DATABASE_URL" -tAc "SELECT 1"' 2>&1)
[ "$out" = 1 ] && ko "the second database's login opens the first database" || ok "the second database's login does not open the first"
rm -f "$W/mdb-first.env"

echo "== multi-database: nothing of project B reaches it, and it reaches nothing out"
DB2IP=$(mdb_ip "$DB2C" "excalibase-net-$PID")
DB2TIP=$(mdb_ip "$DB2C" excalibase-tenants)
reached=
$DOCKER exec "$BC" nc -z -w 3 "$DB2C" 5432 2>/dev/null && reached="$reached by-name"
[ -n "$DB2IP" ] && $DOCKER exec "$BC" nc -z -w 3 "$DB2IP" 5432 2>/dev/null && reached="$reached by-project-address"
[ -n "$DB2TIP" ] && $DOCKER exec "$BC" nc -z -w 3 "$DB2TIP" 5432 2>/dev/null && reached="$reached by-tenant-address"
[ -n "$DB2IP" ] && [ -n "$DB2TIP" ] && [ -z "$reached" ] && ok "B's app reaches A's second database by no name or address" || ko "B's app reached it:$reached ($DB2IP, $DB2TIP)"
B_DB=excalibase-$PID2-postgres
BDBIP=$(mdb_ip "$B_DB" excalibase-tenants)
BAPPIP=$($DOCKER inspect "$BC" --format '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}')
mdb_from "$B_DB" "$DB2TIP" 5432 && ko "B's database reaches A's second database" || ok "B's database cannot reach A's second database"
out=
mdb_from "$DB2C" "$BDBIP" 5432 && out="$out B-database"
mdb_from "$DB2C" "$BAPPIP" 8080 && out="$out B-app"
mdb_from "$DB2C" 169.254.169.254 80 && out="$out metadata"
[ -n "$BDBIP" ] && [ -n "$BAPPIP" ] && [ -z "$out" ] && ok "the second database reaches neither B nor the metadata service" || ko "the second database reached:$out ($BDBIP, $BAPPIP)"

echo "== multi-database: a name two databases share is refused"
DB3=$(mdb_add orders)
st=$(mdb_wait "$DB3" ACTIVE)
case "$st" in ACTIVE*) ;; *) ko "third database: '$DB3' $st" ;; esac
LAST=$(deploys "$PID" "$MID" | json 'd[0]["id"]')
api -X POST "$API/projects/$PID/apps/$MID/deploy" -o "$W/mdb-deploy.out" -w '%{http_code}' > "$W/mdb-deploy.code"
dstate=refused
case "$(cat "$W/mdb-deploy.code")" in 2*) dstate=$(wait_deploy "$PID" "$MID" "$LAST") ;; esac
case "$(cat "$W/mdb-deploy.code") $dstate $(cat "$W/mdb-deploy.out") $(deploys "$PID" "$MID" | head -c 600)" in
  2*" succeeded"*) ko "a deploy went on with 'orders' naming two databases" ;;
  *"more than one database"*) ok "a deploy naming 'orders', which two databases share, is refused" ;;
  *) ko "shared name: $(cat "$W/mdb-deploy.code") $dstate $(head -c 300 "$W/mdb-deploy.out") $(deploys "$PID" "$MID" | head -c 300)" ;;
esac
mdb_on_network "excalibase-$DB3-postgres" "excalibase-net-$PID" 90 || ko "the third database never joined A's network"
mdb_delete "$DB3" && ok "the third database deleted: no container left" || ko "the third database's container is left"
sleep 40
case " $(mdb_networks "excalibase-$DB3-postgres") $($DOCKER network inspect "excalibase-net-$PID" --format '{{range .Containers}}{{.Name}} {{end}}') " in
  *"excalibase-$DB3-postgres"*) ko "the deleted database is back on A's network" ;;
  *) ok "a reconcile after the delete leaves the deleted database off A's network" ;;
esac
api -X POST "$API/projects/$PID/apps/$MID/deploy" >/dev/null
[ "$(wait_deploy "$PID" "$MID" "$LAST")" = succeeded ] && ok "the name is the second database's alone again: the deploy succeeds" || ko "redeploy: $(deploys "$PID" "$MID" | head -c 300)"
MC=$(app_container "$MID")

echo "== multi-database: backed up and restored on its own"
$DOCKER exec "$DB2C" psql -qtAX -U postgres -d orders -c "CREATE TABLE kept (v text); INSERT INTO kept VALUES ('before')" >/dev/null
api -X POST "$API/provision/$DB2/backup/trigger" -o /dev/null
BK=
for i in $(seq 60); do
  BK=$(api "$API/provision/$DB2/backup/list" | json '[b["id"] for b in (d if isinstance(d,list) else d.get("backups",[])) if b.get("status")=="COMPLETED"][-1]')
  [ -n "$BK" ] && break; sleep 5
done
[ -n "$BK" ] && ok "the second database has its own backup ($BK)" || ko "no backup of the second database"
case "$(api "$API/provision/$PID/backup/list")" in *"$BK"*) ko "the first database lists the second's backup" ;; *) ok "the first database's backups do not hold it" ;; esac
$DOCKER exec "$DB2C" psql -qtAX -U postgres -d orders -c "INSERT INTO kept VALUES ('after')" >/dev/null
RJ=$(api -X POST "$API/provision/$DB2/backup/restore" -d "{\"mode\":\"in_place\",\"backupId\":\"$BK\",\"confirmReplace\":true}")
JOB=$(echo "$RJ" | json 'd.get("id","")')
js=
for i in $(seq 200); do
  js=$(api "$API/provision/$DB2/backup/restore/$JOB" | json 'd.get("status","")+" "+(d.get("failureReason") or "")')
  case "$js" in COMPLETED*|FAILED*) break ;; esac
  sleep 3
done
st=$(mdb_wait "$DB2" ACTIVE)
out=$($DOCKER exec "$DB2C" psql -qtAX -U postgres -d orders -c "SELECT string_agg(v, ',') FROM kept" 2>&1)
case "$js $st $out" in COMPLETED*ACTIVE*" before") ok "restored in place from its own backup" ;; *) ko "in-place restore: $js / $st / ${out:0:200} (${RJ:0:200})" ;; esac
mdb_on_network "$DB2C" "excalibase-net-$PID" 90 && ok "the restored database is back on A's network" || ko "after the restore: $(mdb_networks "$DB2C")"
$DOCKER exec "$MC" nc -z -w 3 "$DB2C" 5432 && ok "A's app reaches the restored database" || ko "A's app cannot reach the restored database"

echo "== multi-database: deleting it takes it off A's network"
remove_app "$MID"
mdb_delete "$DB2" && ok "the second database deleted: no container left" || ko "the second database's container is left"
case " $($DOCKER network inspect "excalibase-net-$PID" --format '{{range .Containers}}{{.Name}} {{end}}' 2>/dev/null) " in
  *" $DB2C "*) ko "the deleted database is still on A's network" ;;
  *) ok "the deleted database is on no network of A's" ;;
esac
rm -f "$W/mdb-app.env" "$W/mdb-deploy.out" "$W/mdb-deploy.code"
