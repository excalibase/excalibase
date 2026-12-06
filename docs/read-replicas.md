# Read replicas: lag and promotion (EXC-956)

Flag FEATURE_READREPLICAS, off. Kubernetes installs only.

A read replica is a database that follows a source database and answers reads. Two things are done by hand and never automatically: reading how far a replica is behind, and promoting it.

## Lag

`GET /api/provision/{projectId}/replicas/` lists the replicas of a database. Each running replica carries `lag`:

- `streaming`: the replica is receiving changes from its source right now. False means it is not (a row missing from `pg_stat_wal_receiver`).
- `bytes`: WAL the replica has received but not yet applied, from `pg_stat_wal_receiver` and `pg_last_wal_replay_lsn()`.
- `seconds`: time since the last transaction the replica replayed, from `pg_last_xact_replay_timestamp()`. It is 0 when `bytes` is 0, because an idle source makes that clock grow though nothing is missing.

The control plane runs the read on the replica itself, through the same exec path as its other database reads, with a 5 second limit. A replica that cannot be asked is listed without `lag`; the list never fails for it. A replica still being built has no lag. Studio shows it in the Read replicas card on the project's Settings tab.

## Promote

`POST /api/provision/{projectId}/replicas/{replicaId}/promote` turns the replica into a standalone primary. An Admin of the source's org does it, with a user credential (never a project-bound token). The MCP tool `promote_read_replica` does the same, needs the admin role, and asks twice: the first call describes the replica and what was measured of its lag and returns a token, the second call with that token promotes.

It is one way. The replica stops following its source, can never be a replica again, gets its own credentials, and counts as a project of its own against the org's project limit. Writes the source took after the replica last caught up are not in it.

What it does, in order, holding the replica's project lease:

1. Refuses with 409 if the replica is not a ready replica of this source (not ready, being built, already promoted, another operation running, or no project slot left). Refuses with 503 if the replica's plan has backups and the platform has no backup store.
2. Files the project's own backup credential and ObjectStore, as a new project's are.
3. Reads the live replica cluster, switches `spec.replica` off, opens the owner and app password logins again and names the Barman archiver, then replaces the cluster under the version it read (again if it moved). Nothing about its size is rebuilt: the replica keeps the size it was admitted at, whatever its source's plan has become.
4. Waits until the database accepts writes, then detaches it from the source: drops the replica's streaming login, its pg_hba lines and its ingress policy on the source side.
5. On the promoted database: closes every replication login the base backup carried (a role named `replica_...` that can replicate; a customer role such as `replicator` is left alone) and disables every subscription it carried, so none starts applying a publisher's changes under this database's name. Re-enable one deliberately if it is wanted.
6. Makes the owner Secret CloudNativePG writes for a cluster it bootstraps (`<cluster>-app`), which a replica has none of, so credential rotation keeps working.
7. Gives it its own passwords in the vault, none shared with the source. A login that signs in by certificate keeps its certificate and loses the password it carried.
8. Schedules the backups of its plan and takes the first one at once.
9. Flips the row from replica to primary and records its backup settings in one transaction under the org lock that counts project slots, audits `read_replica.promote`, and removes the streaming password and source CA the replica kept in its namespace.

A step that fails after the cluster was switched answers 502, is audited as `read_replica.promote_unfinished`, and leaves the row a replica; asking again resumes where it stopped and mints and schedules nothing twice. No migration is used: the cluster spec holds "promoted" until the row flips.

## Not covered

- CDC, the realtime watcher and certificate-login roles are not created on the promoted database.
- Single-host installs have no replicas, so no promotion.
- The promotion is one request that answers when it ends (up to the 10 minute wait for the database to accept writes). A 202 with a status to poll was not built.
- The lag in the list is measured on the replica at most every 15 seconds.
