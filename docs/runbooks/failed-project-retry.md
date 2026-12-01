# A customer asks to retry a failed project

Flag `failedretry` must be on (`FEATURE_FAILEDRETRY`); while it is off the route answers `404` and Studio
shows no "Try again". The customer retries from the database Overview. Staff step in only when it refuses.

1. **Read the refusal.** `409` "cleanup not finished": the old namespace is terminating or the failed
   attempt's backups are not cleared; wait a few minutes and retry. `429`: three attempts an hour, five
   minutes apart; the `Retry-After` header or the message says when. `409` "not recoverable": the rollback
   was not proven complete, or the project is protected, a failed restore or upgrade, or already runs
   without a database.
2. **Look at what was recorded.**
   `SELECT at, action, outcome, detail_kind FROM project_audit WHERE project_id = '<id>' ORDER BY at DESC;`
   `SELECT attempted_at FROM retry_attempts WHERE project_id = '<id>' ORDER BY attempted_at DESC;`
3. **Rollback not proven.** Read the project's `rollback_log`. A failed cleanup is finished by the rollback
   sweep; do not retry by hand while one is failing. If the namespace is stuck terminating, follow the
   namespace's own finalizers, never delete the project row.
4. **Never raise the cap with SQL.** The attempts are the customer's protection and ours against a build
   loop; if a project truly needs another attempt, wait for the hour to pass.
5. **After a retry that fails again** the failure reason on the project is the new one; send the customer
   to contact support only after two attempts with the same kind.
