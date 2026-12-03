# Sourced by boot-smoke.sh when DOCUMENTDB_ENGINE=1, after documentdb-journey.sh (EXC-930):
# the engine serves DocumentDB projects as document databases. Two DocumentDB
# projects declare their collections; the platform files each one's engine record;
# a project's key reads and writes its own collections through the engine, and
# project A's token never reaches project B's data. Needs from boot-smoke.sh:
# c ok ko DOCKER PORT T ORG SLUG, and from documentdb-journey.sh: DAPI djson dapi wait_status vault_field.

echo "== documentdb engine"
ORDERS='[{"name":"orders","fields":{"owner":"string","qty":"int"}}]'
engine_project() {
  local r id
  r=$(dapi -X POST "$DAPI/provision/" -d "{\"projectName\":\"$1\",\"orgId\":\"$ORG\",\"databaseType\":\"POSTGRESQL\",\"postgresVersion\":\"17\",\"documentDb\":true}")
  id=$(echo "$r" | djson 'd.get("projectId","")')
  [ -n "$id" ] || { ko "DocumentDB project $1 refused: ${r:0:300}"; return 1; }
  case "$(wait_status "$id" ACTIVE)" in ACTIVE*) ;; *) ko "DocumentDB project $1 not ACTIVE"; return 1 ;; esac
  echo "$id"
}
EA=$(engine_project engine-a); EB=$(engine_project engine-b)
[ -n "$EA" ] && [ -n "$EB" ] && [ "$EA" != "$EB" ] && ok "two DocumentDB projects ACTIVE" || ko "projects: '$EA' '$EB'"

echo "== engine record"
for p in "$EA" "$EB"; do
  [ "$(vault_field "$p" excalibase_document engine)" = documentdb ] && ok "$p: a document record is filed at creation" || ko "$p: no document record"
  [ "$(vault_field "$p" excalibase_document collections)" = "[]" ] && ok "$p: it declares nothing yet" || ko "$p: collections not empty"
  [ -z "$(vault_field "$p" excalibase_app engine)" ] && ok "$p: the Postgres record is untouched" || ko "$p: excalibase_app was replaced"
done
[ "$(vault_field "$EA" excalibase_document password)" != "$(vault_field "$EB" excalibase_document password)" ] && ok "each project has a password of its own" || ko "two projects share the engine password"
[ "$(vault_field "$EA" excalibase_document host)" = "excalibase-$EA-postgres" ] && ok "the record names the gateway by the name its certificate covers" || ko "host: $(vault_field "$EA" excalibase_document host)"

echo "== declare collections"
for p in "$EA" "$EB"; do
  code=$(dapi -o /dev/null -w '%{http_code}' -X PUT "$DAPI/provision/$p/documentdb/collections/" -d "$ORDERS")
  [ "$code" = 200 ] && ok "$p: collections declared" || ko "$p: declare answered $code"
  [ "$(vault_field "$p" excalibase_document collections)" = "$ORDERS" ] && ok "$p: the record carries them" || ko "$p: record collections: $(vault_field "$p" excalibase_document collections)"
done
bad=$(dapi -o /dev/null -w '%{http_code}' -X PUT "$DAPI/provision/$EA/documentdb/collections/" -d '[{"name":"bad name"}]')
[ "$bad" = 400 ] && ok "an invalid declaration is refused (400)" || ko "invalid declaration answered $bad"

engine_token() {
  local key
  key=$(dapi -X POST "$DAPI/projects/$1/sdk-keys/" -d '{"name":"engine-verify","keyType":"secret"}' | djson 'd.get("plaintext","")')
  c -X POST -H 'Content-Type: application/json' "https://api.localhost:$PORT/auth/$SLUG/$1/token" -d "{\"grant_type\":\"api_key\",\"api_key\":\"$key\"}" | djson 'd.get("accessToken","")'
}
E_API=https://api.localhost:$PORT
E_TA=$(engine_token "$EA"); E_TB=$(engine_token "$EB")
[ -n "$E_TA" ] && [ -n "$E_TB" ] && ok "a key for each project exchanged" || ko "tokens: '${E_TA:+a}' '${E_TB:+b}'"
engine_call() { c --max-time 60 -H "Authorization: Bearer $1" -H 'Content-Type: application/json' "${@:2}" -w ' HTTP%{http_code}'; }

echo "== the engine serves the documents"
for i in $(seq 20); do
  E_Q=$(engine_call "$E_TA" -X POST "$E_API/$EA/graphql" -d '{"query":"{ __schema { queryType { fields { name } } } }"}')
  case "$E_Q" in *'"orders"'*) break ;; esac
  sleep 3
done
case "$E_Q" in *'"orders"'*HTTP200) ok "project A's GraphQL schema is its declared collections" ;; *) ko "A schema: ${E_Q:0:400}" ;; esac
case "$E_Q" in *publicNotes*|*'"public'*) ko "A's GraphQL carries SQL tables: ${E_Q:0:300}" ;; *) ok "no SQL tables in a document project's schema" ;; esac
E_W=$(engine_call "$E_TA" -X POST "$E_API/$EA/api/v1/orders" -d '{"owner":"only-a","qty":1}')
case "$E_W" in *HTTP201|*HTTP200) ok "A writes a document through the engine (REST)" ;; *) ko "A write: ${E_W:0:400}" ;; esac
E_W=$(engine_call "$E_TB" -X POST "$E_API/$EB/api/v1/orders" -d '{"owner":"only-b","qty":2}')
case "$E_W" in *HTTP201|*HTTP200) ok "B writes a document through the engine (REST)" ;; *) ko "B write: ${E_W:0:400}" ;; esac
E_GA=$(engine_call "$E_TA" -X POST "$E_API/$EA/graphql" -d '{"query":"{ orders { owner qty } }"}')
case "$E_GA" in *only-a*HTTP200) ok "A reads its document through GraphQL" ;; *) ko "A read: ${E_GA:0:400}" ;; esac
E_GB=$(engine_call "$E_TB" -X POST "$E_API/$EB/graphql" -d '{"query":"{ orders { owner qty } }"}')
case "$E_GB" in *only-b*HTTP200) ok "B reads its document through GraphQL" ;; *) ko "B read: ${E_GB:0:400}" ;; esac

echo "== projects are isolated"
case "$E_GA" in *only-b*) ko "A's answer carries B's data" ;; *) ok "A's answer holds none of B's data" ;; esac
case "$E_GB" in *only-a*) ko "B's answer carries A's data" ;; *) ok "B's answer holds none of A's data" ;; esac
E_X=$(engine_call "$E_TA" -X POST "$E_API/$EB/graphql" -d '{"query":"{ orders { owner qty } }"}')
case "$E_X" in *only-b*) ko "A's token read B's data: ${E_X:0:300}" ;; *HTTP401|*HTTP403|*HTTP404) ok "A's token on B's path is refused (${E_X: -3})" ;; *) ko "A's token on B's path answered: ${E_X:0:300}" ;; esac
E_X=$(engine_call "$E_TA" "$E_API/$EB/api/v1/orders")
case "$E_X" in *only-b*) ko "A's token read B's data over REST: ${E_X:0:300}" ;; *HTTP401|*HTTP403|*HTTP404) ok "A's token on B's REST path is refused (${E_X: -3})" ;; *) ko "A's token on B's REST path answered: ${E_X:0:300}" ;; esac
E_X=$(engine_call "$E_TA" -X POST "$E_API/$EB/api/v1/orders" -d '{"owner":"planted","qty":9}')
case "$E_X" in *HTTP201|*HTTP200) ko "A's token wrote into B" ;; *) ok "A's token cannot write into B (${E_X: -3})" ;; esac
E_GB2=$(engine_call "$E_TB" -X POST "$E_API/$EB/graphql" -d '{"query":"{ orders { owner } }"}')
case "$E_GB2" in *planted*) ko "B holds a document A planted" ;; *) ok "B holds nothing A tried to plant" ;; esac
for bad in "$EA%2f..%2f$EB" "$(echo "$EA" | tr a-z A-Z)" "$EA%20"; do
  E_X=$(engine_call "$E_TA" -X POST "$E_API/$bad/graphql" -d '{"query":"{ orders { owner } }"}')
  case "$E_X" in *only-b*) ko "path $bad reached B's data" ;; *) ok "path $bad answers no data (${E_X: -3})" ;; esac
done

echo "== a project that declares nothing is not served as documents"
EC=$(engine_project engine-c)
if [ -n "$EC" ]; then
  [ -z "$(vault_field "$EC" excalibase_app engine)" ] && ok "C: the engine is still given the Postgres record" || ko "C: excalibase_app replaced"
  E_TC=$(engine_token "$EC")
  E_X=$(engine_call "$E_TC" -X POST "$E_API/$EC/graphql" -d '{"query":"{ __schema { queryType { fields { name } } } }"}')
  case "$E_X" in *'"orders"'*) ko "C serves collections it never declared" ;; *) ok "C serves no collection it never declared (${E_X: -7})" ;; esac
fi

echo "== the documents are in each project's own gateway"
for pair in "$EA:only-a:only-b" "$EB:only-b:only-a"; do
  IFS=: read -r p mine theirs <<< "$pair"
  db=$(vault_field "$p" excalibase_document database)
  found=$(dapi "$DAPI/projects/$p/documentdb/databases/$db/collections/orders/documents?limit=20")
  case "$found" in *"$mine"*) ok "$p: Studio's browser finds the document the engine wrote" ;; *) ko "$p: browser: ${found:0:300}" ;; esac
  case "$found" in *"$theirs"*) ko "$p: its gateway holds the other project's document" ;; *) ok "$p: its gateway holds none of the other project's" ;; esac
done

echo "== a new declaration reaches the engine"
dapi -o /dev/null -X PUT "$DAPI/provision/$EA/documentdb/collections/" -d '[{"name":"orders","fields":{"owner":"string","qty":"int"}},{"name":"notes","fields":{"body":"string"}}]'
for i in $(seq 60); do
  E_Q=$(engine_call "$E_TA" -X POST "$E_API/$EA/graphql" -d '{"query":"{ __schema { queryType { fields { name } } } }"}')
  case "$E_Q" in *'"notes"'*) break ;; esac
  sleep 5
done
case "$E_Q" in *'"notes"'*) ok "a collection declared later is served" ;; *) ko "notes never appeared: ${E_Q:0:300}" ;; esac

echo "== pause and resume"
dapi -X POST "$DAPI/provision/$EA/pause" -o /dev/null
case "$(wait_status "$EA" PAUSED)" in PAUSED*) ok "A paused" ;; *) ko "A did not pause" ;; esac
E_X=$(engine_call "$E_TA" -X POST "$E_API/$EA/graphql" -d '{"query":"{ orders { owner } }"}')
case "$E_X" in *only-a*) ko "a paused project answered with data" ;; *) ok "a paused project answers no data (${E_X: -3})" ;; esac
E_X=$(engine_call "$E_TB" -X POST "$E_API/$EB/graphql" -d '{"query":"{ orders { owner } }"}')
case "$E_X" in *only-b*HTTP200) ok "B is unaffected by A's pause" ;; *) ko "B during A's pause: ${E_X:0:300}" ;; esac
dapi -X POST "$DAPI/provision/$EA/resume" -o /dev/null
case "$(wait_status "$EA" ACTIVE)" in ACTIVE*) ok "A resumed" ;; *) ko "A did not resume" ;; esac
for i in $(seq 40); do
  E_X=$(engine_call "$E_TA" -X POST "$E_API/$EA/graphql" -d '{"query":"{ orders { owner } }"}')
  case "$E_X" in *only-a*HTTP200) break ;; esac
  sleep 5
done
case "$E_X" in *only-a*HTTP200) ok "A serves its documents again after the resume" ;; *) ko "A after resume: ${E_X:0:300}" ;; esac

echo "== no secret in a log"
engine_pw=$(vault_field "$EA" excalibase_document password)
leaked=
for name in excalibase-provisioning excalibase-graphql excalibase-auth; do
  logs_have "$name" "$engine_pw" && leaked="$leaked $name"
done
[ -n "$engine_pw" ] && [ -z "$leaked" ] && ok "the engine's password is in no platform log" || ko "the engine's password appears in:$leaked"
