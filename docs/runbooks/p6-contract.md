# P6 contract: foreign keys, NOT NULL and no mirror triggers (migrations 000158 and 000159)

Not to be deployed without the owner's yes. There is no rollback except restoring the platform
database: the migration deletes the leftover rows of removed projects, drops the mirror triggers and
raises the compatibility floor, so the previous release refuses to start on it.

## Rollout order: old pods must be gone before the migration runs

This is a contract step (`scripts/check-migration-compat.py` classifies 000158 so and requires the floor raise, which the file does; `TestOldBinaryRefusesStartAfterContract` proves a release that knows only 157 refuses to start on it). The migration runs in the platform chart's pre-upgrade migrate Job (OPERATOR.md, "Migrations run before the pods change") or, where a chart has no such Job, at the boot of the first new pod; either way the OLD pods are still serving unless you stop them. The old pods write container rows through the mirror triggers, which 000158 drops, and the new NOT NULL checks refuse such writes. So, for this release only:

1. Scale the platform Deployment to zero (`kubectl -n excalibase-platform scale deploy/provisioning --replicas=0`) and wait until no old pod is left.
2. Run the upgrade (`helm upgrade --timeout 15m`): the migrate Job runs with no old writer, then the new pods start above the floor.
3. On single host or Docker, stop the old container before starting the new one (the server migrates at boot).

`helm rollback` is not a way back: the older release refuses to start above the floor. Restore the backup (see "After a restore").

## Pre-deploy step: run the migration once on the platform chart

The restore rehearsal (knowledge runbook `runbooks/p6-restore-rehearsal.md`) ran the migration as a one-off Job with this repo's `charts/provisioning`, which has no pre-upgrade migrate Job. Before prod, run the same rehearsal once with the platform chart in excalibase-service (its `provisioning-migrate` pre-upgrade Job, with the old Deployment scaled to zero first), on a throwaway cluster and a copy of the platform database, and write the timings down. Do not deploy P6 until that has been done; P6 is also not to be deployed without the owner's yes.

## Before

1. **Take a platform database backup** and note its time. This is the only way back.
2. **Queued log deletions need nothing.** They go by project id and outlive their project (Loki finishes them up to a day later), so they are not keyed and never stop the migration.
3. **Look at what the migration will do** (read only; it does the same itself and refuses on its own):
   - databases with no container: `SELECT project_id FROM database_instances d WHERE NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = d.container_id);` must be empty.
   - apps and sites that name no container, and that no database or container made for their project id can resolve, must be none:
     `SELECT project_id, id FROM apps t WHERE NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = t.container_id) AND NOT EXISTS (SELECT 1 FROM database_instances d WHERE d.project_id = t.project_id) AND NOT EXISTS (SELECT 1 FROM projects p WHERE p.legacy_id = t.project_id);` (same for `sites`).
   - the container parity alert is clear.

## Read-only pre-deploy check: would 000158 refuse, and what would it delete

Run this on the platform database any time before the outage window (it only reads). Every `refuses:` line must be 0, or the migration stops and changes nothing. (A row that names a container which is gone is never repaired: it is deleted, or it makes the migration refuse if it is an app or a site. A row with no container is repaired from its database or its project id first.) A `deletes:` line is a count of leftover rows of removed projects that the migration removes and records; a large number there is worth a look, not a stop. A queued log deletion is not part of this: it needs no container.

```sql
SELECT 'refuses: databases with no container' AS check_name, count(*) AS n FROM database_instances d WHERE NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = d.container_id)
UNION ALL
SELECT 'refuses: apps with no container', count(*) FROM apps t WHERE NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = t.container_id) AND (t.container_id IS NOT NULL OR (NOT EXISTS (SELECT 1 FROM database_instances d WHERE d.project_id = t.project_id) AND NOT EXISTS (SELECT 1 FROM projects p WHERE p.legacy_id = t.project_id)))
UNION ALL
SELECT 'refuses: sites with no container', count(*) FROM sites t WHERE NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = t.container_id) AND (t.container_id IS NOT NULL OR (NOT EXISTS (SELECT 1 FROM database_instances d WHERE d.project_id = t.project_id) AND NOT EXISTS (SELECT 1 FROM projects p WHERE p.legacy_id = t.project_id)))
UNION ALL
SELECT 'deletes: abuse_suspension_apps', count(*) FROM abuse_suspension_apps t WHERE NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = t.container_id) AND (t.container_id IS NOT NULL OR (NOT EXISTS (SELECT 1 FROM database_instances d WHERE d.project_id = t.project_id) AND NOT EXISTS (SELECT 1 FROM projects p WHERE p.legacy_id = t.project_id)))
UNION ALL
SELECT 'deletes: app_build_attempts', count(*) FROM app_build_attempts t WHERE NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = t.container_id) AND (t.container_id IS NOT NULL OR (NOT EXISTS (SELECT 1 FROM database_instances d WHERE d.project_id = t.project_id) AND NOT EXISTS (SELECT 1 FROM projects p WHERE p.legacy_id = t.project_id)))
UNION ALL
SELECT 'deletes: app_deploys', count(*) FROM app_deploys t WHERE NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = t.container_id) AND (t.container_id IS NOT NULL OR (NOT EXISTS (SELECT 1 FROM database_instances d WHERE d.project_id = t.project_id) AND NOT EXISTS (SELECT 1 FROM projects p WHERE p.legacy_id = t.project_id)))
UNION ALL
SELECT 'deletes: app_domains', count(*) FROM app_domains t WHERE NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = t.container_id) AND (t.container_id IS NOT NULL OR (NOT EXISTS (SELECT 1 FROM database_instances d WHERE d.project_id = t.project_id) AND NOT EXISTS (SELECT 1 FROM projects p WHERE p.legacy_id = t.project_id)))
UNION ALL
SELECT 'deletes: app_previews', count(*) FROM app_previews t WHERE NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = t.container_id) AND (t.container_id IS NOT NULL OR (NOT EXISTS (SELECT 1 FROM database_instances d WHERE d.project_id = t.project_id) AND NOT EXISTS (SELECT 1 FROM projects p WHERE p.legacy_id = t.project_id)))
UNION ALL
SELECT 'deletes: app_git_connections', count(*) FROM app_git_connections t WHERE NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = t.container_id) AND (t.container_id IS NOT NULL OR (NOT EXISTS (SELECT 1 FROM database_instances d WHERE d.project_id = t.project_id) AND NOT EXISTS (SELECT 1 FROM projects p WHERE p.legacy_id = t.project_id)))
UNION ALL
SELECT 'deletes: credit_paused_services', count(*) FROM credit_paused_services t WHERE NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = t.container_id) AND (t.container_id IS NOT NULL OR (NOT EXISTS (SELECT 1 FROM database_instances d WHERE d.project_id = t.project_id) AND NOT EXISTS (SELECT 1 FROM projects p WHERE p.legacy_id = t.project_id)))
UNION ALL
SELECT 'deletes: log_drains', count(*) FROM log_drains t WHERE NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = t.container_id) AND (t.container_id IS NOT NULL OR (NOT EXISTS (SELECT 1 FROM database_instances d WHERE d.project_id = t.project_id) AND NOT EXISTS (SELECT 1 FROM projects p WHERE p.legacy_id = t.project_id)))
UNION ALL
SELECT 'deletes: project_app_network', count(*) FROM project_app_network t WHERE NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = t.container_id) AND (t.container_id IS NOT NULL OR (NOT EXISTS (SELECT 1 FROM database_instances d WHERE d.project_id = t.project_id) AND NOT EXISTS (SELECT 1 FROM projects p WHERE p.legacy_id = t.project_id)))
UNION ALL
SELECT 'deletes: project_members', count(*) FROM project_members t WHERE NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = t.container_id) AND (t.container_id IS NOT NULL OR (NOT EXISTS (SELECT 1 FROM database_instances d WHERE d.project_id = t.project_id) AND NOT EXISTS (SELECT 1 FROM projects p WHERE p.legacy_id = t.project_id)))
UNION ALL
SELECT 'deletes: site_build_visible_secrets', count(*) FROM site_build_visible_secrets t WHERE NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = t.container_id) AND (t.container_id IS NOT NULL OR (NOT EXISTS (SELECT 1 FROM database_instances d WHERE d.project_id = t.project_id) AND NOT EXISTS (SELECT 1 FROM projects p WHERE p.legacy_id = t.project_id)))
UNION ALL
SELECT 'deletes: site_builds', count(*) FROM site_builds t WHERE NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = t.container_id) AND (t.container_id IS NOT NULL OR (NOT EXISTS (SELECT 1 FROM database_instances d WHERE d.project_id = t.project_id) AND NOT EXISTS (SELECT 1 FROM projects p WHERE p.legacy_id = t.project_id)))
UNION ALL
SELECT 'deletes: site_deploy_attempts', count(*) FROM site_deploy_attempts t WHERE NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = t.container_id) AND (t.container_id IS NOT NULL OR (NOT EXISTS (SELECT 1 FROM database_instances d WHERE d.project_id = t.project_id) AND NOT EXISTS (SELECT 1 FROM projects p WHERE p.legacy_id = t.project_id)))
UNION ALL
SELECT 'deletes: site_deploy_code', count(*) FROM site_deploy_code t WHERE NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = t.container_id) AND (t.container_id IS NOT NULL OR (NOT EXISTS (SELECT 1 FROM database_instances d WHERE d.project_id = t.project_id) AND NOT EXISTS (SELECT 1 FROM projects p WHERE p.legacy_id = t.project_id)))
UNION ALL
SELECT 'deletes: site_deploy_tokens', count(*) FROM site_deploy_tokens t WHERE NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = t.container_id) AND (t.container_id IS NOT NULL OR (NOT EXISTS (SELECT 1 FROM database_instances d WHERE d.project_id = t.project_id) AND NOT EXISTS (SELECT 1 FROM projects p WHERE p.legacy_id = t.project_id)))
UNION ALL
SELECT 'deletes: site_deploys', count(*) FROM site_deploys t WHERE NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = t.container_id) AND (t.container_id IS NOT NULL OR (NOT EXISTS (SELECT 1 FROM database_instances d WHERE d.project_id = t.project_id) AND NOT EXISTS (SELECT 1 FROM projects p WHERE p.legacy_id = t.project_id)))
UNION ALL
SELECT 'deletes: site_git_connections', count(*) FROM site_git_connections t WHERE NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = t.container_id) AND (t.container_id IS NOT NULL OR (NOT EXISTS (SELECT 1 FROM database_instances d WHERE d.project_id = t.project_id) AND NOT EXISTS (SELECT 1 FROM projects p WHERE p.legacy_id = t.project_id)))
UNION ALL
SELECT 'deletes: site_git_states', count(*) FROM site_git_states t WHERE NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = t.container_id) AND (t.container_id IS NOT NULL OR (NOT EXISTS (SELECT 1 FROM database_instances d WHERE d.project_id = t.project_id) AND NOT EXISTS (SELECT 1 FROM projects p WHERE p.legacy_id = t.project_id)))
UNION ALL
SELECT 'deletes: site_hostnames', count(*) FROM site_hostnames t WHERE NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = t.container_id) AND (t.container_id IS NOT NULL OR (NOT EXISTS (SELECT 1 FROM database_instances d WHERE d.project_id = t.project_id) AND NOT EXISTS (SELECT 1 FROM projects p WHERE p.legacy_id = t.project_id)))
UNION ALL
SELECT 'deletes: site_previews', count(*) FROM site_previews t WHERE NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = t.container_id) AND (t.container_id IS NOT NULL OR (NOT EXISTS (SELECT 1 FROM database_instances d WHERE d.project_id = t.project_id) AND NOT EXISTS (SELECT 1 FROM projects p WHERE p.legacy_id = t.project_id)))
UNION ALL
SELECT 'deletes: site_server_visible_secrets', count(*) FROM site_server_visible_secrets t WHERE NOT EXISTS (SELECT 1 FROM projects p WHERE p.id = t.container_id) AND (t.container_id IS NOT NULL OR (NOT EXISTS (SELECT 1 FROM database_instances d WHERE d.project_id = t.project_id) AND NOT EXISTS (SELECT 1 FROM projects p WHERE p.legacy_id = t.project_id)))
ORDER BY 1;
```

## What 000158 does, in one transaction (fails fast after 10 seconds on a lock)

1. Locks the 28 tables against writes (`SHARE ROW EXCLUSIVE`; reads continue), so nothing slips in between its checks and its constraints. Just before it drops the triggers it takes `ACCESS EXCLUSIVE` on all of them in one statement (the drops and the checks need it, and one statement fixes the lock order); that stops reads too, for the few milliseconds the statements take.
2. Refuses, naming a count and the first rows, when a database row has no container, or an app or a site names none. A refusal changes nothing.
3. Fills a missing `container_id` from the row's database, then from the container made for its project id.
4. Deletes the rows that name a container that is gone (what the old delete trigger left behind on purpose), and records the count per table as a resolved `container_sync_errors` row: `SELECT table_name, message FROM container_sync_errors WHERE trigger_name = 'R4';`
5. Adds an index on each `container_id` that lacks one, drops the mirror triggers and their functions, adds the foreign keys and the NOT NULL checks as `NOT VALID` (new writes obey them at once), and raises the floor.

000159 validates them (`VALIDATE CONSTRAINT` lets writes through), then makes the columns NOT NULL (no scan: the validated check proves it) and drops the checks.

## If it fails

The file is one transaction, so a failure changed nothing, but golang-migrate leaves the version dirty. Follow `failed-migration.md`: read the error (it is the refusal above), force the previous version, fix the cause, run again. A `lock timeout` means writers were busy: run again.

## After a restore

Restoring the pre-P6 backup puts the schema back as 000157 left it and the data as it was. Run the previous release against it.
