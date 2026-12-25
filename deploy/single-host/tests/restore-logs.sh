# Sourced by boot-smoke.sh (EXC-1275): a restore that fails answers with fixed words, and the cause is only in
# the log. restore_mark names the time before a restore is asked for; restore_why prints what provisioning and
# the engine proxy logged from then on, with anything that looks like a credential taken out.
restore_mark() { date -u +%Y-%m-%dT%H:%M:%SZ; }
restore_redact() {
  sed -E \
    -e 's#([a-z0-9+]+://)[^ /"@]+@#\1[redacted]@#g' \
    -e 's#(Bearer|Basic) +[A-Za-z0-9+/._=-]+#\1 [redacted]#g' \
    -e 's#eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_.-]+#[redacted]#g' \
    -e "s#((PASSWORD|IDENTIFIED +BY) +)'[^']*'#\1'[redacted]'#gI" \
    -e 's#(MYSQL_PWD=)[^ "&,]+#\1[redacted]#g' \
    -e 's#hv[sbr]\.[A-Za-z0-9_-]+#[redacted]#g' \
    -e 's#((password|passwd|secret|token|api_?key|access_?key|signature|credential|authorization)[A-Za-z0-9_-]*"?[=:] *"?)[^ "&,]+#\1[redacted]#gI'
}
# Provisioning logs every request and the journeys poll, so neither end of the log alone holds the cause: the
# lines that name a failure are printed first, then the newest.
restore_why() {
  local service lines
  for service in provisioning engine-proxy; do
    echo "== $service since $1"
    lines=$($COMPOSE $P logs --no-color -t --since "$1" "$service" 2>&1 | restore_redact)
    grep -iE 'restore|error|warn|fail|refus' <<< "$lines" | head -n 100
    echo "== $service, the newest lines"
    tail -n 200 <<< "$lines"
  done
}
