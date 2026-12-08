-- Nothing reads these tables yet and the mirror is derived, so the down file removes everything it added.
DROP TRIGGER IF EXISTS org_members_mirror_delete ON org_members;
DROP TRIGGER IF EXISTS org_members_mirror_update ON org_members;
DROP TRIGGER IF EXISTS org_members_mirror_insert ON org_members;
DROP FUNCTION IF EXISTS iam_mirror_org_member();
DROP FUNCTION IF EXISTS iam_managed_policy_for_role(TEXT);
DROP TABLE IF EXISTS iam_attachments;
DROP TABLE IF EXISTS iam_policies;
