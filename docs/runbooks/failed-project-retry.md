# A customer asks to retry a failed project

Flag `failedretry` must be on (`FEATURE_FAILEDRETRY`); while it is off the route answers `404` and Studio
shows no "Try again". An organisation Admin retries from the database
Overview or with `POST /api/provision/{id}/retry`. Staff step in only when it refuses.

1. **Read the refusal.** `409` "we are still cleaning up the failed attempt" or "the failed
   attempt's backups could not be cleared yet": the old namespace is terminating, the automatic cleanup has not
   finished its removal, or the backups are not cleared; wait a few minutes and retry. If it stays, read the
   rollback log and the cleanup alert. `429`: three attempts an hour, five minutes apart; the
   `Retry-After` header or the message says when. `409` "this project cannot be retried automatically": the
   rollback was not proven complete, or the project is protected, a failed restore or upgrade, a project restored from another project, or already
   runs without a database. `409` "only a failed project can be retried": the project is not failed. On Kubernetes this is also the answer after a retry whose build failed (the project then runs without a database): use `POST /api/provision/{id}/database` for the next attempt.
   `409` with a plan-budget body: the organisation's plan has no room for the database at its current size;
   free some room or move the plan, then retry (if the request was already recorded, the audit shows
   `retry_finished` `refused`).
   `409` "created in another deployment mode": the project belongs to a Kubernetes install and this one is a
   single host, or the other way round. `503` "not available on this install": the attempt or audit store is
   not wired.
2. **Look at what was recorded.**
   `SELECT at, action, outcome, detail_kind FROM project_audit WHERE project_id = '<id>' ORDER BY at DESC;`
   `SELECT attempted_at FROM retry_attempts WHERE project_id = '<id>' ORDER BY attempted_at DESC;`
3. **Rollback not proven.** Read the project's `rollback_log`. A failed cleanup is finished by the rollback
   sweep; do not retry by hand while one is failing. If the namespace is stuck terminating, follow the
   namespace's own finalizers, never delete the project row.
4. **Never raise the cap with SQL.** The attempts are the customer's protection and ours against a build
   loop; if a project truly needs another attempt, wait for the hour to pass.
5. **After a retry that fails again** the failure reason on the project is the new one; send the customer
   to contact support only after two attempts with the same kind (staff policy, not enforced in code).
   On Kubernetes a second attempt goes through `POST /api/provision/{id}/database`, not `/retry`.
