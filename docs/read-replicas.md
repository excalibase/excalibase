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

`POST /api/provision/{projectId}/replicas/{replicaId}/promote` turns the replica into a standalone primary. An Admin of the source's org does it, with a user credential (never a project-bound token). The MCP tool `promote_read_replica` does the same and asks twice: the first call describes the replica and its lag and returns a token, the second call with that token promotes.

It is one way. The replica stops following its source, can never be a replica again, gets its own credentials, and counts as a project of its own against the org's project limit. Writes the source took after the replica last caught up are not in it.

What it does, in order, holding the replica's project lease:

1. Refuses with 409 if the replica is not a ready replica of this source (not ready, being built, already promoted, another operation running, or no project slot left).
2. Marks the replica cluster promoted (`spec.replica.enabled=false`) and waits until it accepts writes.
3. Detaches it from the source: drops the replica's streaming login, its pg_hba lines and its ingress policy on the source side.
4. Gives it its own owner and app credentials in the vault. No password is shared with the source.
5. Flips the row from replica to primary in one transaction under the org lock that counts project slots, and audits `read_replica.promote`.

A step that fails after the cluster was switched answers 502 and leaves the row a replica; asking again resumes where it stopped. No migration is used: the cluster spec holds "promoted" until the row flips.

## Not covered

- Backups of the promoted database are not set up by promotion.
- CDC, the realtime watcher and certificate-login roles are not created on the promoted database.
- Single-host installs have no replicas, so no promotion.
- The streaming secrets left in the replica's namespace are not removed.
