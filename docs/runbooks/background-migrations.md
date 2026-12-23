# Customer migrations that run in the background (EXC-1155)

A customer migration that is still going after 20 seconds answers `202` and runs on in the control plane
(see `docs/schema-changes-postgres.md`). This is what an operator needs to know.

- **Where it lives.** The run is a goroutine of the replica that took the request. Its record is a row of
  `migration_history_records` with `status = 'RUNNING'`; `heartbeatAt` moves every 30 seconds, `replica` names the owner.
  Two replicas never run one database's migrations at once: they share an advisory lock in the customer's database.
- **Its sessions are named.** The run's database sessions carry `application_name = 'excalibase-migration:<record id>'`
  in `pg_stat_activity`, so a stuck one is found by name, never by process id.
- **A pod that dies.** Its heartbeat stops. The reaper, on the replica that leads, takes a run for dead after 90 seconds
  without a heartbeat (it checks every 30), ends the sessions with that name in the customer's database (which frees the
  lock) and saves the record as `FAILED`. A versioned script that was still working is "rolled back and nothing applied";
  anything else says it may be partly applied. A database that cannot be reached leaves the record `RUNNING` and is tried
  again on the next pass; nothing is guessed.
- **Before a rollout.** A rollout ends the migrations running on the pods it replaces, after the 30-second stop. List them
  first: `SELECT project_id, id, record->>'name', record->>'startedAt' FROM migration_history_records WHERE record->>'status' = 'RUNNING';`.
  Wait for them, or accept that they are ended and recorded as interrupted.
- **Limits.** `MIGRATION_BACKGROUND_TIMEOUT` (default 15 minutes, every plan) bounds each statement and the whole run.
  A replica runs at most 8 at once.
- **A RUNNING record that does not end.** If it stays after several minutes with no leader replica reaping (look for
  "migration reaper" in the logs), check that one replica holds the leader lock, and that the customer's database is
  reachable from the control plane.
