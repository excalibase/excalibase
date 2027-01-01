# Read replicas: lag and promotion (EXC-956)

Kubernetes installs only.

A read replica is a database that follows a source database and answers reads. Two things are done by hand and never automatically: reading how far a replica is behind, and promoting it.

## Lag

`GET /api/provision/{projectId}/replicas/` lists the replicas of a database. Each running replica carries `lag`:

- `streaming`: the replica is receiving changes from its source right now. False means it is not (a row missing from `pg_stat_wal_receiver`).
- `state`: whether it gets its source's changes.
  - `receiving`: it does.
  - `not_receiving`: it does not, and the source still keeps the changes it lacks, so it can catch up.
  - `lost`: it can no longer catch up, because the source no longer keeps the changes it needs. Delete it and create a new one. Said only when the source itself answered so.
  - `source_stopped`: its source is paused, so there is nothing to receive.
  - `unknown`: it receives nothing, and what it lacks is not known: its source gave no usable answer, or the replica was just started and still reads its own files.
- `dataUntil`: when the source made the last change the replica holds, from `pg_last_xact_replay_timestamp()`. Only while it is not receiving, and left out when the replica names no time. On a quiet source it is older than the moment the replica stopped.
- `bytes`: while receiving, the WAL the replica has received but not yet applied, from `pg_stat_wal_receiver` and `pg_last_wal_replay_lsn()`. While `not_receiving` or `lost`, the WAL the source has written since. Left out when it is not known, never 0 instead.
- `seconds`: time since the last transaction the replica replayed, from `pg_last_xact_replay_timestamp()`. It is 0 when `bytes` is 0, because an idle source makes that clock grow though nothing is missing. Left out while the replica is not receiving.

The control plane runs the read on the replica itself, through the same exec path as its other database reads. Only a replica that is not receiving is asked two questions more, one of them on its source; one limit of 5 seconds holds for all. A replica that cannot be asked is listed without `lag`; the list never fails for it. A replica still being built has no lag. Studio shows it in the Read replicas card on the project's Settings tab.

Platform staff get one alert when a replica has not been receiving for 10 minutes, or at once when it is `lost`. It closes when the replica receives again, its source is paused, or the replica is deleted or promoted. A replica that receives but applies slowly raises none.

## Promote

`POST /api/provision/{projectId}/replicas/{replicaId}/promote` turns the replica into a standalone primary. An Admin of the source's org does it, with a user credential (never a project-bound token). The MCP tool `promote_read_replica` does the same, needs the admin role, and asks twice: the first call describes the replica and what was measured of its lag and returns a token, the second call with that token promotes.

The promotion runs in the background, because it can take minutes. The POST checks everything that can refuse it (step 1 below), claims the promotion and answers `202` with where it stands:

```json
{"replicaId": "proj-rep00001", "state": "running", "statusUrl": "/api/provision/proj-src00001/replicas/proj-rep00001/promotion"}
```

`GET /api/provision/{projectId}/replicas/{replicaId}/promotion` (any member of the source project) answers the same shape with `state` one of `pending`, `running`, `done` or `failed`. `failed` carries a `message`, a safe sentence: the cause is in the server log, never in the answer. `404` means the replica is not one of this source's, or no promotion was asked for. Poll every few seconds until `done` or `failed`. Asking again while one runs answers the run that is going; asking again after `failed` starts it again and finishes what is left. The MCP tool `promote_read_replica` returns the same answer with a poll hint, and `get_read_replica_promotion` reads the status. Studio polls it for you.

The run holds the replica's project lease to its end, and a promotion-run key of its own that nothing else takes, and does not stop when the caller hangs up. Reading the status looks only at the run key, so a poll never makes another operation busy: `running` means a process holds the run, `pending` means the row is marked and none does. Its state is kept on the replica's row (`current_stage` is `PROMOTING` and the step column reads `promoting from <source>` while it runs; a failure is kept in the failure columns; a finished one leaves `promoted from <source>`). The list marks such a replica `promoting: true`, so Studio shows a run after a reload.

Every pod resumes marked promotions at start and then every minute until it is told to stop, under the replica's lease, reading only the marked rows (`current_stage = 'PROMOTING'`; no index and no migration are needed for a table this size), so a rolling deploy that stopped the pod holding a run is picked up by whichever pod is left; a replica the resume refuses (not ready, project busy) keeps its mark and is tried again. A primary that a crash left marked, after the row flipped and before the end was recorded, is settled the same way and reads `done`. A resumed run, and a settled primary, writes the outcome audit with the actor `system`; an outcome that comes before the audit writer is registered is kept and delivered, not dropped.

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

A step that fails after the cluster was switched ends the run as `failed`, is audited as `read_replica.promote_unfinished`, and leaves the row a replica; asking again resumes where it stopped and mints and schedules nothing twice. No migration is used: the cluster spec holds "promoted" until the row flips. Audit: `read_replica.promote_requested` when the 202 is given (not again when a second ask joins a run that is going), then `read_replica.promote` or `read_replica.promote_unfinished` when the run ends, written on a context the caller cannot cancel.

## Not covered

- CDC, the realtime watcher and certificate-login roles are not created on the promoted database.
- Single-host installs have no replicas, so no promotion.
- A promotion that failed on the database's side, not the platform's, still waits at most 10 minutes for the database to accept writes before it is reported `failed`.
- The status of a promoted database reads `done` while its step column still names the promotion; another feature that rewrites the step column ends that answer with a 404, and Studio stops polling on it.
- The lag in the list is measured on the replica at most every 15 seconds.

## MySQL read replicas (design note, not built)

Postgres replicas stream from the source through CloudNativePG. MySQL projects run on the MOCO operator (ADR 0041), and MOCO can do the same job, so a MySQL replica is possible. Nothing of it is built or flagged; this is what it would take.

What MOCO offers ([clustering.md](https://github.com/cybozu-go/moco/blob/main/docs/clustering.md), [usage.md, "Creating a cluster that replicates data from an external mysqld"](https://github.com/cybozu-go/moco/blob/main/docs/usage.md)): a `MySQLCluster` with `spec.replicationSourceSecretName` set is an _intermediate primary_. MOCO copies the donor with the MySQL clone plugin (state `Cloning`), then replicates asynchronously from it, and the instance stays read-only. The Secret holds `HOST`, `PORT`, `USER`, `PASSWORD`, `INIT_USER` and `INIT_PASSWORD`. Setting the field to `null` stops the replication, and the cluster becomes a writable primary of its own. That is the manual promotion, and nothing promotes it by itself. The pinned images are in `server-go/internal/config/mysql_catalog.yaml`; MOCO needs the replica on the same MySQL version as the donor.

How it would map to the Postgres design:

1. Create: a second `MySQLCluster` (`<replica>-mysql`) in a namespace of its own, one copy, the source's image. On the source, create the two accounts MOCO's docs describe (`clone-donor` with `BACKUP_ADMIN, REPLICATION SLAVE`, and `clone-init`), install `mysql_clone.so`, and file their passwords in a Secret in the replica's namespace. This is the counterpart of `EnsureReplicaStreamingAccess`, and its undo must drop both accounts.
2. Network: the source's namespace policy admits the replica namespace to the source's MySQL port, as the Postgres replica's ingress policy does; the donor address is the source's `moco-<cluster>-primary` Service.
3. Promote: patch the cluster to drop `replicationSourceSecretName`, wait for the primary pod to be ready and writable, then do the same detach steps (drop the donor accounts, new vault passwords, backups, flip the row).
4. Reads: the replica's read-only login is the source's, as for Postgres.

Risks:

- `partial_revokes` must be on at the donor, or replication breaks silently (MOCO's docs say so). Projects made by this platform get MOCO's defaults, which set it; older or imported sources must be checked first.
- The clone plugin takes a physical copy, and the donor must hold GTIDs and binary logs long enough for the replica to catch up. A replica that falls behind past the donor's binlog retention cannot resume and has to be rebuilt.
- MOCO's own accounts and the platform's logins arrive with the clone and carry the source's passwords: a promotion must replace every one, as the Postgres promotion does, and end the donor accounts first.
- A donor failover moves the primary; the replica follows the Service, but a replica that was reading an old primary can hold errant transactions, and MOCO then refuses to rejoin it (docs: "Limitations"). Rebuild it.
- MOCO has no way to remove copies, so a promoted replica keeps whatever it was made with (ADR 0041, `ErrMySQLScaleDown`).
- Backups: MOCO backups are a `BackupPolicy` per cluster; a promotion must create one, and the first backup must be taken at once.
- The clone makes the donor busy (I/O and a brief metadata lock); a replica must be refused on a busy or small source plan, as the Postgres one is.
- Nothing here has run on a cluster. Before building, run one clone and one promotion on k3s the way `moco_backup_wait_k3s_test.go` does.
