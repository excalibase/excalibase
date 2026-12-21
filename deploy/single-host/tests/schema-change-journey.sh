# Sourced by boot-smoke.sh (EXC-1100): a change made in Studio reaches the engine at once, not when its
# caches expire. The engine has already served this project (the data plane steps), so each step below
# reads through a cached schema and cached permissions, and is preceded by the answer before the change.
# Needs from boot-smoke.sh: c ok ko PORT T PID AT.

LATE_Q='{"query":"{ publicLateArrivals { id body } }"}'
LATE_GRANT=https://studio.localhost:$PORT/api/provision/$PID/permissions/tables/public.late_arrivals/roles/anon/select
late_as_key() { c -X POST -H "Authorization: Bearer $AT" -H 'Content-Type: application/json' https://api.localhost:$PORT/$PID/graphql -d "$LATE_Q"; }
late_as_anon() { c -X POST -H 'Content-Type: application/json' https://api.localhost:$PORT/$PID/graphql -d "$LATE_Q"; }
late_row() { grep -q 'late row'; }
# within_seconds <command...>: true as soon as the command is, for 10 seconds at most (the caches live 30 minutes).
within_seconds() {
  local i
  for i in $(seq 10); do "$@" && return 0; sleep 1; done
  return 1
}
key_reads_late() { late_as_key | late_row; }
anon_reads_late() { late_as_anon | late_row; }
anon_refused_late() { ! anon_reads_late; }

echo "== a schema change in Studio reaches the engine at once"
before=$(late_as_key)
case "$before" in *publicLateArrivals*) ok "before the table exists GraphQL has no such field" ;; *) ko "before the table: $before" ;; esac
q=$(c -X POST -H "Authorization: Bearer $T" -H 'Content-Type: application/json' https://studio.localhost:$PORT/api/schema/$PID/query -d '{"query":"CREATE TABLE late_arrivals (id serial primary key, body text not null); INSERT INTO late_arrivals (body) VALUES ('"'"'late row'"'"');"}' -w ' %{http_code}')
case "$q" in *" 200") ok "table created through Studio's API" ;; *) ko "create table: $q" ;; esac
within_seconds key_reads_late && ok "GraphQL serves the new table" || ko "the new table is still unknown to the engine: $(late_as_key)"

echo "== a permission change in Studio reaches the engine at once"
anon_reads_late && ko "anonymous read of the new table without a grant: $(late_as_anon)" || ok "no grant, no anonymous read"
g=$(c -X PUT -H "Authorization: Bearer $T" -H 'Content-Type: application/json' "$LATE_GRANT" -d '{"filter":{},"columns":"*"}' -w ' %{http_code}')
case "$g" in *" 200") ok "anonymous select granted" ;; *) ko "grant: $g" ;; esac
applied=
within_seconds anon_reads_late && applied=1
[ -n "$applied" ] && ok "the grant applies" || ko "the engine does not see the grant: $(late_as_anon)"
g=$(c -o /dev/null -w '%{http_code}' -X DELETE -H "Authorization: Bearer $T" "$LATE_GRANT")
[ "$g" = 204 ] && ok "grant removed" || ko "remove grant: $g"
# A grant that never applied cannot show that its removal did.
if [ -n "$applied" ] && within_seconds anon_refused_late; then ok "the removed grant no longer applies"; else ko "removed grant (it applied: ${applied:-no}): $(late_as_anon)"; fi
