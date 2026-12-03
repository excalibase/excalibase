# A project container is stuck in DELETED and will not go

The previous release deletes a whole project in one step, after its teardown. Its delete trigger on
`database_instances` (T3) then removes the container row, unless an app or a site still belongs to
the project: then it marks the container (`projects.status = 'DELETED'`, `deleted_at` set) and writes
an info row to `container_sync_errors`. The previous release deletes apps and sites first, so a mark
is a guard and not the normal path. A mark that stays is what this runbook is for.

1. **Find the marked containers and why.**
   `SELECT id, org_id, name, legacy_id, deleted_at FROM projects WHERE status = 'DELETED';`
   `SELECT at, key, message FROM container_sync_errors WHERE trigger_name = 'T3' AND resolved_at IS NULL;`
   The `key` is the database id the project had; it is also the `legacy_id` of the container.
2. **List what holds it.** Apps: `SELECT id, name, status FROM apps WHERE project_id = '<key>';`
   Sites: `SELECT id, name, hostname FROM sites WHERE project_id = '<key>';`
3. **Delete those through the normal app and site delete** (Studio, the API or MCP), never with SQL:
   a running app or a deployed Worker needs its teardown to run. If a delete itself fails, fix that
   first; the container is not the problem.
4. **Let the container go.** Once no app or site is left, remove the mark with one statement that
   re-checks itself, so it cannot race a re-created project:
   `DELETE FROM projects WHERE id = '<container id>' AND status = 'DELETED'
    AND NOT EXISTS (SELECT 1 FROM apps WHERE project_id = '<key>')
    AND NOT EXISTS (SELECT 1 FROM sites WHERE project_id = '<key>');`
   The scheduled sweep and the admin action `finish-teardown` do the same later in this epic; until
   they ship this statement is the way.
5. **Close the record.**
   `UPDATE container_sync_errors SET resolved_at = now() WHERE trigger_name = 'T3' AND key = '<key>' AND resolved_at IS NULL;`
   The parity check alerts on every unresolved row, so the alert clears on its next run.

If the same project id is created again while the mark is there, the container is reused (its mark
is cleared and its status goes back to ACTIVE) when the org is the same; with another org a new
container is made and the mismatch is recorded in `container_sync_errors`.

Since P6 (migration 000163) the mirror triggers are gone: `Store.Delete` does what the delete trigger
did, and marks the container the same way. The sweep removes a marked container together with the rows
that name it (the foreign keys refuse to remove it before them). A queued log deletion does not keep a
container: it goes by project id and has no key to it.
