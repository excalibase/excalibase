# A platform migration failed or left the schema dirty

EXC-764 runs several expand and contract migrations on the platform database. golang-migrate marks
a file dirty before it runs it and leaves it dirty when it fails, so the next run, and every pod
that starts, refuses with `the platform schema is dirty at migration N`. Prod has no safety net
after a platform-db migration (helm rollback runs no hook), so go through these steps in order.

1. **Read why it failed.** On Kubernetes: `kubectl -n excalibase-platform logs job/provisioning-migrate`
   (a failed Job is kept). On single host: the output of `docker run ... migrate`.
2. **Look at the state.** `SELECT version, dirty FROM schema_migrations;` Version N with `dirty = true`
   means file N failed.
3. **Confirm what ran.** A migration file is sent as one statement batch, so it is one implicit
   transaction and a failed file normally changed nothing. Check by looking for what file N creates
   (for 000139: `\d projects`, `\d container_sync_errors`, the column `database_instances.container_id`,
   and the triggers `dbi_t1_container_insert`, `dbi_t2_container_update`, `dbi_t3_container_delete`).
   Nothing present: go on. Something present: stop, a file ran outside one transaction; ask before
   changing anything.
4. **Force the previous version.** In one transaction:
   `UPDATE schema_migrations SET version = N-1, dirty = false;` and check the row afterwards.
5. **Fix the cause, then run the migration again** (`helm upgrade`, or `migrate` by hand). Migration
   000139 can be run again safely: it uses IF NOT EXISTS, replaces its functions and triggers, and its
   backfill skips rows that already have a container.

## 000139 refuses on purpose

The first statement of 000139 stops the migration when any `database_instances.project_id` starts
with `prj-`, the prefix of the new containers. The error names the ids. Nothing has changed at that
point, so force the previous version as in step 4. Those ids cannot be renamed casually (cluster
names, vault paths and CDC subjects are built from them): report them to the owner and wait for a
decision before running R1.

## Before a release carries a migration of this epic

Boot that release in AIO with prod's flag set first. Before the contract release (R4), restore a
platform-db backup into a scratch cluster and run the migration there. Prod values stay in the
carried-forward file, never in the repo.
