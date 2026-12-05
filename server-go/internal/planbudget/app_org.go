package planbudget

// OrgAppsFrom gives every app the org that owns it, as AppOrgID: the org of its project
// container (named by container_id, or by a prj- project id), else the org of its database.
// An app whose database is gone still reserves compute for its container's org, so reading
// the org through the database alone would let it escape the budget, credit and suspension.
const OrgAppsFrom = `apps a
	LEFT JOIN projects pc ON pc.id = COALESCE(a.container_id, a.project_id)
	LEFT JOIN database_instances d ON d.project_id = a.project_id`

// AppOrgID is the org column of OrgAppsFrom.
const AppOrgID = `COALESCE(pc.org_id, d.org_id)`
