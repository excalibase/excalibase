# Sourced by boot-smoke.sh when DOCUMENTDB=1 and DOCUMENTDB_REALTIME=1 (EXC-929),
# after documentdb-journey.sh (its mongo helper): realtime on DocumentDB on a
# single host. Two DocumentDB projects, each with a document watcher on the bus:
# a Mongo client's insert, update and delete reach the project's own subjects
# with the documents decoded, the other project's subjects carry none of it, a
# collection an owner turned back from FULL has its updates and deletes withheld
# and counted, and deleting a project stops its watcher. Subscribers of two
# roles through the engine are not walked here yet: that needs the engine serving
# document projects (#798, engine #274/#275) and document permission rules.
# Needs from boot-smoke.sh: c ok ko DOCKER PORT T ORG W TESTS, and mongo, dapi,
# djson, wait_status from documentdb-journey.sh.

NATS_BOX=$(mirror_ref docker.io/natsio/nats-box:0.14.5@sha256:0784ab710aefaf6ef037ed797ee7dcde613c6ad208c4dbff1945fc7c1b5b5375)

docwatcher_of() { echo "excalibase-$1-docwatcher"; }
# documents_sql <project> <sql>: the DocumentDB database's superuser over its socket.
documents_sql() { $DOCKER exec "excalibase-$1-postgres" psql -qtAX -U postgres -d postgres -c "$2" 2>&1; }
# collection_table <project> <collection>: the table DocumentDB keeps it in.
collection_table() {
  echo "documentdb_data.documents_$(documents_sql "$1" "SELECT collection_id FROM documentdb_api_catalog.collections WHERE database_name = 'shop' AND collection_name = '$2'")"
}
# listen <project> <file>: everything published under the project's subjects, in the background.
listen() {
  : > "$2"
  $DOCKER run --rm --name "smoke-listen-$1" --network excalibase-cdc "$NATS_BOX" \
    nats sub -s nats://nats:4222 --raw "cdc.$1.>" >> "$2" 2>&1 &
  sleep 3
}
stop_listening() { $DOCKER rm -f "smoke-listen-$1" >/dev/null 2>&1; }
# published <file> <operation> <text>: a change of that kind carrying text arrived.
published() {
  for i in $(seq 40); do
    grep -i "\"$2\"" "$1" | grep -qF "$3" && return 0
    sleep 1
  done
  return 1
}
# withheld <project> <reason>: the document watcher's count of changes withheld for that reason.
withheld() {
  $DOCKER run --rm --network "container:$(docwatcher_of "$1")" --entrypoint sh "$NATS_BOX" -c \
    'wget -qO- http://127.0.0.1:8080/metrics' 2>/dev/null |
    awk -v r="reason=\"$2\"" '$1 ~ /^cdc_documentdb_events_withheld_total/ && index($1, r) { print $2 }' | head -1
}
new_documents_project() {
  local r pid st
  r=$(dapi -X POST "$DAPI/provision/" -d "{\"projectName\":\"$1\",\"orgId\":\"$ORG\",\"databaseType\":\"POSTGRESQL\",\"postgresVersion\":\"17\",\"documentDb\":true}")
  pid=$(echo "$r" | djson 'd.get("projectId","")')
  st=$(wait_status "$pid" ACTIVE)
  case "$st" in ACTIVE*) echo "$pid" ;; *) echo "" ;; esac
}

echo "== documentdb realtime: a new project gets a document watcher"
$DOCKER pull -q "$NATS_BOX" >/dev/null 2>&1
RA=$(new_documents_project docs-live-a); RB=$(new_documents_project docs-live-b)
[ -n "$RA" ] && [ -n "$RB" ] && ok "two DocumentDB projects ACTIVE ($RA, $RB)" || ko "DocumentDB projects: '$RA' '$RB'"
for i in $(seq 30); do [ "$($DOCKER inspect "$(docwatcher_of "$RA")" --format '{{.State.Running}}' 2>/dev/null)" = true ] && break; sleep 2; done
[ "$($DOCKER inspect "$(docwatcher_of "$RA")" --format '{{.State.Running}}' 2>/dev/null)" = true ] \
  && ok "document watcher $(docwatcher_of "$RA") runs" || ko "no document watcher: $($DOCKER ps -a --filter name=-docwatcher --format '{{.Names}} {{.Status}}')"
wnets=$($DOCKER inspect "$(docwatcher_of "$RA")" --format '{{range $k,$v := .NetworkSettings.Networks}}{{$k}} {{end}}' 2>/dev/null)
[ "$wnets" = "excalibase-cdc excalibase-tenants " ] && ok "document watcher on excalibase-cdc and excalibase-tenants only" || ko "document watcher networks: '$wnets'"
[ "$(documents_sql "$RA" 'SHOW wal_level')" = logical ] && ok "the new DocumentDB database decodes logically" || ko "wal_level: $(documents_sql "$RA" 'SHOW wal_level')"
slot=$(documents_sql "$RA" "SELECT active FROM pg_replication_slots WHERE slot_name = 'cdc_documentdb'")
for i in $(seq 30); do [ "$slot" = t ] && break; sleep 2; slot=$(documents_sql "$RA" "SELECT active FROM pg_replication_slots WHERE slot_name = 'cdc_documentdb'"); done
[ "$slot" = t ] && ok "the cdc_documentdb slot is streaming" || ko "slot: $(documents_sql "$RA" 'SELECT slot_name, active FROM pg_replication_slots')"

echo "== documentdb realtime: a Mongo client's changes reach the project's subjects"
AUSER=$(dapi "$DAPI/provision/$RA/credentials" | djson 'd["username"]'); APASS=$(vault_field "$RA" admin password)
listen "$RA" "$W/live-a"; listen "$RB" "$W/live-b"
mongo "$RA" "$AUSER" "$APASS" 'const o = db.getSiblingDB("shop").orders;
  o.insertOne({_id: "r1", owner: "alice", total: 5});
  o.updateOne({_id: "r1"}, {$set: {owner: "bob"}});
  o.deleteOne({_id: "r1"})' >/dev/null
table=$(collection_table "$RA" orders)
[ "$(documents_sql "$RA" "SELECT relreplident FROM pg_class WHERE oid = '$table'::regclass")" = f ] \
  && ok "a collection created by a Mongo client logs whole documents" || ko "replica identity of $table"
published "$W/live-a" insert alice && ok "the insert is published with the document" || ko "no insert: $(head -c 400 "$W/live-a")"
published "$W/live-a" update bob && ok "the update is published" || ko "no update: $(head -c 400 "$W/live-a")"
published "$W/live-a" delete r1 && ok "the delete is published" || ko "no delete: $(head -c 400 "$W/live-a")"
grep -q BSONHEX "$W/live-a" && ko "raw bson was published" || ok "documents are decoded, no raw bson on the bus"
grep -qF alice "$W/live-b" && ko "project $RB's subjects carry $RA's document" || ok "the other project's subjects carry none of it"

echo "== documentdb realtime: a collection turned back from FULL is withheld"
mongo "$RA" "$AUSER" "$APASS" 'db.getSiblingDB("shop").plain.insertOne({_id: "p1", note: "first"})' >/dev/null
documents_sql "$RA" "ALTER TABLE $(collection_table "$RA" plain) REPLICA IDENTITY DEFAULT" >/dev/null
before=$(withheld "$RA" partial_image)
mongo "$RA" "$AUSER" "$APASS" 'db.getSiblingDB("shop").plain.updateOne({_id: "p1"}, {$set: {note: "second"}})' >/dev/null
sleep 5
grep -qF second "$W/live-a" && ko "an update without the whole old document was published" || ok "the partial update is not published"
after=$(withheld "$RA" partial_image)
[ "${after:-0}" != "${before:-0}" ] && [ -n "$after" ] && ok "the watcher counts it withheld ($before -> $after)" || ko "withheld count: '$before' -> '$after'"
stop_listening "$RA"; stop_listening "$RB"

echo "SKIP subscribers through the engine (two roles, a foreign project): the engine does not serve document projects to the platform yet, so nothing here stands in for them"

echo "== documentdb realtime: deleting the project stops its document watcher"
# Deletion keeps a grace period (documentdb-journey.sh): the project stops now and is removed later.
dapi -X PATCH "$DAPI/provision/$RB/deletion-protection" -d '{"enabled":false}' -o /dev/null
del=$(dapi -X DELETE "$DAPI/provision/$RB/" -d '{}' -o /dev/null -w '%{http_code}')
case "$del" in 2*) ;; *) ko "deleting $RB answered $del" ;; esac
wait_status "$RB" PENDING_DELETION >/dev/null
running() { $DOCKER ps -q --filter name="$(docwatcher_of "$1")"; }
[ -z "$(running "$RB")" ] && [ -n "$(running "$RA")" ] \
  && ok "a deleted project's document watcher stopped, the other's still runs" || ko "$(docwatcher_of "$RB") outlived its project, or $(docwatcher_of "$RA") stopped"
