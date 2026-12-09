-- Nothing reads the table outside this release, so the down file removes everything it added.
DROP TRIGGER IF EXISTS iam_policies_guard_held_edit ON iam_policies;
DROP FUNCTION IF EXISTS iam_guard_held_policy_edit();
DROP TABLE IF EXISTS iam_service_account_attachments;
DROP INDEX IF EXISTS service_accounts_id_org;
