# Sourced by boot-smoke.sh when DOCUMENTDB=1 and DOCUMENTDB_REALTIME=1 (EXC-929),
# after documentdb-journey.sh (its mongo helper): realtime on DocumentDB on a
# single host. Two DocumentDB projects, each with a document watcher on the bus:
# a Mongo client's insert, update and delete reach the project's own subjects
# with the documents decoded, each project's subjects carry its own changes and
# none of the other's, a collection an owner turned back from FULL has its
# update and its delete withheld and counted, and deleting a project stops its
# watcher. With DOCUMENTDB_ENGINE=1 and GRAPHQL_IMAGE (an engine that serves
# document projects, documentdb-engine-journey.sh) subscribers through the
# engine are walked too: a project's token is refused on the other's path, and
# each project's subscriber receives its own project's changes only. The
# multi-tenant engine does not serve DocumentDB realtime yet (EXC-929): while it
# closes the subscriptions with surface_not_served, and for nothing else, that
# part prints a SKIP.
# Needs from boot-smoke.sh: c ok ko DOCKER PORT T ORG W TESTS, and mongo, dapi,
# djson, wait_status from documentdb-journey.sh; for the engine leg SLUG, and
# engine_token and engine_call from documentdb-engine-journey.sh.

NATS_BOX=$(mirror_ref docker.io/natsio/nats-box:0.14.5@sha256:0784ab710aefaf6ef037ed797ee7dcde613c6ad208c4dbff1945fc7c1b5b5375)

docwatcher_of() { echo "excalibase-$1-docwatcher"; }
# documents_sql <project> <sql>: the DocumentDB database's superuser over its socket.
documents_sql() { $DOCKER exec "excalibase-$1-postgres" psql -qtAX -U postgres -d postgres -c "$2" 2>&1; }
# collection_table <project> <collection>: the table DocumentDB keeps it in.
collection_table() {
  echo "documentdb_data.documents_$(documents_sql "$1" "SELECT collection_id FROM documentdb_api_catalog.collections WHERE database_name = 'shop' AND collection_name = '$2'")"
}
# on_bus <command...>: a command in a container on the bus network.
on_bus() { $DOCKER run --rm --network excalibase-cdc "$NATS_BOX" "$@" 2>/dev/null; }
# listen <project> <file>: everything published under the project's subjects, in the background, once NATS
# lists the subscription. The label is how a run that died has its listeners removed (wipe_managed).
listen() {
  local subscriptions
  : > "$2"
  $DOCKER run --rm --label excalibase.smoke=listen --name "smoke-listen-$1" --network excalibase-cdc "$NATS_BOX" \
    nats sub -s nats://nats:4222 --raw "cdc.$1.>" >> "$2" 2>&1 &
  for i in $(seq 30); do
    subscriptions=$(on_bus wget -qO- 'http://nats:8222/connz?subs=1')
    # NATS writes the subject's ">" as \u003e.
    case "$subscriptions" in *"\"cdc.$1."*) return 0 ;; esac
    sleep 1
  done
  return 1
}
stop_listening() { $DOCKER rm -f "smoke-listen-$1" >/dev/null 2>&1; }
# seen <file> <operation> <collection> [<field> <value>]: the file holds such a change (bus_events.py).
seen() { python3 "$TESTS/bus_events.py" "$@"; }
# published: seen, within 40 seconds.
published() {
  for i in $(seq 40); do
    seen "$@" && return 0
    sleep 1
  done
  return 1
}
# withheld <project> <reason>: the document watcher's count of changes withheld for that reason.
withheld() {
  local metrics
  metrics=$($DOCKER run --rm --network "container:$(docwatcher_of "$1")" --entrypoint sh "$NATS_BOX" -c \
    'wget -qO- http://127.0.0.1:8080/metrics' 2>/dev/null)
  awk -v r="reason=\"$2\"" '$1 ~ /^cdc_documentdb_events_withheld_total/ && index($1, r) { total += $2 } END { printf "%d\n", total }' <<< "$metrics"
}
# withheld_past <project> <reason> <count>: the count once it has passed <count>, or as it stands after 40 seconds.
withheld_past() {
  local now=
  for i in $(seq 40); do
    now=$(withheld "$1" "$2")
    [ "${now:-0}" -gt "${3:-0}" ] 2>/dev/null && break
    sleep 1
  done
  echo "$now"
}
watcher_runs() { [ "$($DOCKER inspect "$(docwatcher_of "$1")" --format '{{.State.Running}}' 2>/dev/null)" = true ]; }
mongo_login() { dapi "$DAPI/provision/$1/credentials" | djson 'd["username"]'; }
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
for p in "$RA" "$RB"; do
  for i in $(seq 30); do watcher_runs "$p" && break; sleep 2; done
  watcher_runs "$p" && ok "document watcher $(docwatcher_of "$p") runs" \
    || ko "no document watcher for $p: $($DOCKER ps -a --filter name=-docwatcher --format '{{.Names}} {{.Status}}')"
done
wnets=$($DOCKER inspect "$(docwatcher_of "$RA")" --format '{{range $k,$v := .NetworkSettings.Networks}}{{$k}} {{end}}' 2>/dev/null)
[ "$wnets" = "excalibase-cdc excalibase-tenants " ] && ok "document watcher on excalibase-cdc and excalibase-tenants only" || ko "document watcher networks: '$wnets'"
[ "$(documents_sql "$RA" 'SHOW wal_level')" = logical ] && ok "the new DocumentDB database decodes logically" || ko "wal_level: $(documents_sql "$RA" 'SHOW wal_level')"
for p in "$RA" "$RB"; do
  slot=
  for i in $(seq 30); do
    slot=$(documents_sql "$p" "SELECT active FROM pg_replication_slots WHERE slot_name = 'cdc_documentdb'")
    [ "$slot" = t ] && break
    sleep 2
  done
  [ "$slot" = t ] && ok "$p: the cdc_documentdb slot is streaming" || ko "$p slot: $(documents_sql "$p" 'SELECT slot_name, active FROM pg_replication_slots')"
done

echo "== documentdb realtime: a Mongo client's changes reach the project's subjects"
AUSER=$(mongo_login "$RA"); APASS=$(vault_field "$RA" admin password)
BUSER=$(mongo_login "$RB"); BPASS=$(vault_field "$RB" admin password)
listen "$RA" "$W/live-a" && listen "$RB" "$W/live-b" && ok "a listener on each project's subjects" || ko "NATS lists no listener: $(head -c 300 "$W/live-a" "$W/live-b")"
mongo "$RA" "$AUSER" "$APASS" 'const o = db.getSiblingDB("shop").orders;
  o.insertOne({_id: "r1", owner: "alice", total: 5});
  o.updateOne({_id: "r1"}, {$set: {owner: "bob"}});
  o.deleteOne({_id: "r1"})' >/dev/null
table=$(collection_table "$RA" orders)
[ "$(documents_sql "$RA" "SELECT relreplident FROM pg_class WHERE oid = '$table'::regclass")" = f ] \
  && ok "a collection created by a Mongo client logs whole documents" || ko "replica identity of $table"
published "$W/live-a" INSERT orders owner alice && ok "the insert is published with the document" || ko "no insert: $(head -c 400 "$W/live-a")"
published "$W/live-a" UPDATE orders owner bob && ok "the update is published" || ko "no update: $(head -c 400 "$W/live-a")"
published "$W/live-a" DELETE orders _id r1 && ok "the delete is published with the document's id" || ko "no delete: $(head -c 800 "$W/live-a")"
grep -q BSONHEX "$W/live-a" && ko "raw bson was published" || ok "documents are decoded, no raw bson on the bus"

echo "== documentdb realtime: each project's subjects carry its own changes only"
mongo "$RB" "$BUSER" "$BPASS" 'db.getSiblingDB("shop").orders.insertOne({_id: "b1", owner: "bela"})' >/dev/null
published "$W/live-b" INSERT orders owner bela && ok "the other project's own change reaches its subjects" || ko "nothing on $RB's subjects: $(head -c 400 "$W/live-b")"
grep -qF alice "$W/live-b" && ko "project $RB's subjects carry $RA's document" || ok "$RB's subjects carry none of $RA's documents"
grep -qF bela "$W/live-a" && ko "project $RA's subjects carry $RB's document" || ok "$RA's subjects carry none of $RB's documents"

echo "== documentdb realtime: a collection turned back from FULL is withheld"
mongo "$RA" "$AUSER" "$APASS" 'db.getSiblingDB("shop").plain.insertOne({_id: "p1", note: "first"})' >/dev/null
published "$W/live-a" INSERT plain note first && ok "the collection's insert is published" || ko "no insert on plain: $(tail -c 400 "$W/live-a")"
documents_sql "$RA" "ALTER TABLE $(collection_table "$RA" plain) REPLICA IDENTITY DEFAULT" >/dev/null
before=$(withheld "$RA" partial_image)
mongo "$RA" "$AUSER" "$APASS" 'db.getSiblingDB("shop").plain.updateOne({_id: "p1"}, {$set: {note: "second"}})' >/dev/null
updated=$(withheld_past "$RA" partial_image "${before:-0}")
[ "${updated:-0}" -gt "${before:-0}" ] 2>/dev/null && ok "the watcher counts the update withheld (${before:-0} -> $updated)" || ko "withheld after the update: '$before' -> '$updated'"
mongo "$RA" "$AUSER" "$APASS" 'db.getSiblingDB("shop").plain.deleteOne({_id: "p1"})' >/dev/null
deleted=$(withheld_past "$RA" partial_image "${updated:-0}")
[ "${deleted:-0}" -gt "${updated:-0}" ] 2>/dev/null && ok "the watcher counts the delete withheld ($updated -> $deleted)" || ko "withheld after the delete: '$updated' -> '$deleted'"
# An insert is still published: once it has arrived, anything published before it has too.
mongo "$RA" "$AUSER" "$APASS" 'db.getSiblingDB("shop").plain.insertOne({_id: "p2", note: "after"})' >/dev/null
published "$W/live-a" INSERT plain note after && ok "a later insert on the collection is published" || ko "no later insert on plain: $(tail -c 400 "$W/live-a")"
if seen "$W/live-a" UPDATE plain || grep -qF second "$W/live-a"; then ko "an update without the whole old document was published"; else ok "the partial update is not published"; fi
seen "$W/live-a" DELETE plain && ko "a delete without the whole old document was published" || ok "the partial delete is not published"
stop_listening "$RA"; stop_listening "$RB"

if [ -n "${DOCUMENTDB_ENGINE:-}" ] && [ -n "${GRAPHQL_IMAGE:-}" ]; then
  echo "== documentdb realtime: subscribers through the engine"
  LIVE='[{"name":"orders","fields":{"owner":"string","qty":"int"}}]'
  # A 409 right after a project is created is a lease another operation still holds (EXC-739 round: seen once, 8 ms
  # after 12 s of ACTIVE); the declaration is tried again for 30 s on a 409 only, and the answer is shown if it stays.
  declare_orders() {
    local p=$1 code= body=
    for i in $(seq 15); do
      body=$(dapi -w ' HTTP%{http_code}' -X PUT "$DAPI/provision/$p/documentdb/collections/" -d "$LIVE")
      code=${body##*HTTP}
      [ "$code" = 409 ] || break
      sleep 2
    done
    [ "$code" = 200 ] || ko "$p: declaring orders answered $code after $i tries: ${body:0:300}"
  }
  for p in "$RA" "$RB"; do declare_orders "$p"; done
  LTA=$(engine_token "$RA"); LTB=$(engine_token "$RB")
  [ -n "$LTA" ] && [ -n "$LTB" ] && ok "a key for each project exchanged" || ko "tokens: '${LTA:+a}' '${LTB:+b}'"
  # subscribable <project> <token>: the engine's schema has the collection's subscription.
  subscribable() {
    local answer=
    for i in $(seq 40); do
      answer=$(engine_call "$2" -X POST "https://api.localhost:$PORT/$1/graphql" -d '{"query":"{ __schema { subscriptionType { fields { name } } } }"}')
      case "$answer" in *'"ordersChanges"'*HTTP200) return 0 ;; esac
      sleep 3
    done
    echo "${answer:0:300}"
    return 1
  }
  subscribable "$RA" "$LTA" && subscribable "$RB" "$LTB" && ok "each project's schema has ordersChanges" || ko "no ordersChanges subscription"
  # subscriber <project on the path> <token> <file>: a subscriber to orders for two minutes, in the background,
  # once the engine has taken its subscription, refused it or closed it; its pid is in SUBSCRIBER.
  subscriber() {
    : > "$3"
    python3 "$TESTS/realtime_subscriber.py" "$PORT" "$1" "$2" ordersChanges "$3" 120 2>> "$3.err" &
    SUBSCRIBER=$!
    for i in $(seq 30); do
      grep -q '^ready\|^closed' "$3" && break
      kill -0 "$SUBSCRIBER" 2>/dev/null || break
      sleep 1
    done
    grep -q '^ready' "$3"
  }
  # delivered <file> <operation> <text>: such a change reached the subscriber, within 40 seconds; 2 once the
  # engine has closed the subscription instead.
  delivered() {
    for i in $(seq 40); do
      awk -v operation="\"$2\"" -v text="$3" '!/^ready/ && !/^closed/ && index($0, operation) && index($0, text) { found = 1 } END { exit !found }' "$1" && return 0
      grep -q '^closed' "$1" && return 2
      sleep 1
    done
    return 1
  }
  # refusal <file>: the code the engine closed the subscription with.
  refusal() { sed -n '/^closed /{s/.*"message": *"\([^"]*\)".*/\1/p;q}' "$1"; }
  engine_write() {
    local written
    written=$(engine_call "$2" -X POST "https://api.localhost:$PORT/$1/api/v1/orders" -d "{\"owner\":\"$3\",\"qty\":1}")
    case "$written" in *HTTP201|*HTTP200) ;; *) ko "$1's write through the engine: ${written:0:300}" ;; esac
  }
  subscribers=
  # A's token on B's path, before any change is made.
  subscriber "$RB" "$LTA" "$W/sub-foreign"
  subscribers="$subscribers $SUBSCRIBER"
  case "$(cat "$W/sub-foreign.err")" in
    *"401 Unauthorized"*|*"403 Forbidden"*|*"404 Not Found"*) ok "$RA's token cannot open a subscription on $RB's path ($(tail -1 "$W/sub-foreign.err"))" ;;
    *) ko "$RA's token on $RB's path was not refused: $(head -c 300 "$W/sub-foreign" "$W/sub-foreign.err")" ;;
  esac
  subscriber "$RA" "$LTA" "$W/sub-a"
  subscribers="$subscribers $SUBSCRIBER"
  subscriber "$RB" "$LTB" "$W/sub-b"
  subscribers="$subscribers $SUBSCRIBER"
  engine_write "$RA" "$LTA" only-a
  engine_write "$RB" "$LTB" only-b
  delivered "$W/sub-a" INSERT only-a; got_a=$?
  delivered "$W/sub-b" INSERT only-b; got_b=$?
  if [ "$got_a" = 0 ] && [ "$got_b" = 0 ]; then
    ok "each project's subscriber receives its own project's insert"
    grep -qF only-b "$W/sub-a" && ko "$RA's subscriber received $RB's document" || ok "$RA's subscriber receives none of $RB's changes"
    grep -qF only-a "$W/sub-b" && ko "$RB's subscriber received $RA's document" || ok "$RB's subscriber receives none of $RA's changes"
    echo "SKIP two roles on one collection: every token in this smoke is a secret key's, the service role, which no permission rule judges; it needs end users of two roles signed in through auth, which no single-host journey does yet"
  elif [ "$got_a" = 2 ] && [ "$got_b" = 2 ] && [ "$(refusal "$W/sub-a")" = surface_not_served ] && [ "$(refusal "$W/sub-b")" = surface_not_served ]; then
    echo "SKIP subscribers through the engine (delivery, two roles): the multi-tenant engine does not serve DocumentDB realtime yet (EXC-929); it closes each project's own subscription with surface_not_served"
  else
    ko "subscribers through the engine: $RA $(tail -c 300 "$W/sub-a" "$W/sub-a.err") $RB $(tail -c 300 "$W/sub-b" "$W/sub-b.err")"
  fi
  grep -qF only- "$W/sub-foreign" && ko "$RA's token received a change on $RB's path" || ok "nothing is delivered to $RA's token on $RB's path"
  for pid in $subscribers; do kill "$pid" 2>/dev/null; done
else
  echo "SKIP subscribers through the engine: the smoke's default engine image (1.5.0) does not serve document projects; run with DOCUMENTDB_ENGINE=1 and GRAPHQL_IMAGE naming an engine build that has engine #275. Even then the multi-tenant engine does not serve DocumentDB realtime yet (EXC-929)"
fi

echo "== documentdb realtime: deleting the project stops its document watcher"
# Deletion keeps a grace period (documentdb-journey.sh): the project stops now and is removed later.
if watcher_runs "$RA" && watcher_runs "$RB"; then ok "both document watchers run before the delete"; else ko "a document watcher stopped before the delete: $($DOCKER ps -a --filter name=-docwatcher --format '{{.Names}} {{.Status}}')"; fi
dapi -X PATCH "$DAPI/provision/$RB/deletion-protection" -d '{"enabled":false}' -o /dev/null
del=$(dapi -X DELETE "$DAPI/provision/$RB/" -d '{}' -o /dev/null -w '%{http_code}')
case "$del" in 2*) ;; *) ko "deleting $RB answered $del" ;; esac
st=$(wait_status "$RB" PENDING_DELETION)
case "$st" in PENDING_DELETION*) ok "$RB is pending deletion" ;; *) ko "$RB after the delete: $st" ;; esac
for i in $(seq 30); do watcher_runs "$RB" || break; sleep 2; done
watcher_runs "$RB" && ko "$(docwatcher_of "$RB") outlived its project" || ok "the deleted project's document watcher stopped"
watcher_runs "$RA" && ok "the other project's document watcher still runs" || ko "$(docwatcher_of "$RA") stopped with another project's delete"
