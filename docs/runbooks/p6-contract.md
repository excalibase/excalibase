# P6 contract: foreign keys, NOT NULL and no mirror triggers (migrations 000163 and 000164)

Not to be deployed without the owner's yes. There is no rollback except restoring the platform
database: the migration deletes the leftover rows of removed projects, drops the mirror triggers and
raises the compatibility floor, so the previous release refuses to start on it.

## Rollout order: old pods must be gone before the migration runs

This is a contract step (`scripts/check-migration-compat.py` classifies 000163 so and requires the floor raise, which the file does; `TestOldBinaryRefusesStartAfterContract` proves a release that knows only 162 refuses to start on it). On Kubernetes the `provisioning-migrate` pre-upgrade Job runs while the OLD pods still serve (OPERATOR.md, "Migrations run before the pods change"). The old pods write container rows through the mirror triggers, which 000163 drops, and the new NOT NULL checks refuse such writes. So, for this release only:

1. Scale the platform Deployment to zero (`kubectl -n excalibase-platform scale deploy/provisioning --replicas=0`) and wait until no old pod is left.
2. Run the upgrade (`helm upgrade --timeout 15m`): the migrate Job runs with no old writer, then the new pods start above the floor.
3. On single host or Docker, stop the old container before starting the new one (the server migrates at boot).

`helm rollback` is not a way back: the older release refuses to start above the floor. Restore the backup (see "After a restore").

## Before

1. **Take a platform database backup** and note its time. This is the only way back.
2. **Drain queued log deletions.** `SELECT project_id, state FROM project_log_deletions WHERE state IN ('pending','requested');`
   Rows of projects that are already gone have no container; the migration refuses while any is queued.
3. **Look at what the migration will do** (read only; it does the same itself and refuses on its own):
   - databases with no container: `SELECT project_id FROM database_instances d WHERE NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = d.container_id);` must be empty.
   - apps and sites that name no container, and that no database or container made for their project id can resolve, must be none:
     `SELECT project_id, id FROM apps t WHERE NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = t.container_id) AND NOT EXISTS (SELECT 1 FROM database_instances d WHERE d.project_id = t.project_id) AND NOT EXISTS (SELECT 1 FROM projects p WHERE p.legacy_id = t.project_id);` (same for `sites`).
   - the container parity alert is clear.

## What 000163 does, in one transaction (fails fast after 10 seconds on a lock)

1. Locks the 27 tables against writes (`SHARE ROW EXCLUSIVE`; reads continue), so nothing slips in between its checks and its constraints.
2. Refuses, naming a count and the first rows, when a database row has no container, or an app, a site or an unfinished log deletion names none. A refusal changes nothing.
3. Fills a missing `container_id` from the row's database, then from the container made for its project id.
4. Deletes the rows that name a container that is gone (what the old delete trigger left behind on purpose), and records the count per table as a resolved `container_sync_errors` row: `SELECT table_name, message FROM container_sync_errors WHERE trigger_name = 'R4';`
5. Adds an index on each `container_id` that lacks one, drops the mirror triggers and their functions, adds the foreign keys and the NOT NULL checks as `NOT VALID` (new writes obey them at once), and raises the floor.

000164 validates them (`VALIDATE CONSTRAINT` lets writes through), then makes the columns NOT NULL (no scan: the validated check proves it) and drops the checks.

## If it fails

The file is one transaction, so a failure changed nothing, but golang-migrate leaves the version dirty. Follow `failed-migration.md`: read the error (it is the refusal above), force the previous version, fix the cause, run again. A `lock timeout` means writers were busy: run again.

## After a restore

Restoring the pre-P6 backup puts the schema back as 000162 left it and the data as it was. Run the previous release against it.
