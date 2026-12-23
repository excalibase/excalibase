package routepolicy

import "github.com/excalibase/provisioning-poc/internal/authz"

// containerRows cover the project container API (EXC-764 P4), always mounted. A {projectId} here may be a container id or the id
// of one of its databases.
var containerRows = []Row{
	{Methods: get, Pattern: "/api/projects", Auth: AuthSession, Action: authz.ProjectList, Owner: OwnerNone, Discloses: NoSecret, Note: "lists the containers of the caller's own orgs"},
	{Methods: post, Pattern: "/api/projects", Trust: trustNone, Auth: AuthSession, Action: authz.ProjectCreate, Owner: OwnerNone, BodyOrgRole: roleAdmin, Unbound: true, Note: "creates an empty project; the handler needs the create-project right in the org and a free slot"},
	{Methods: get, Pattern: "/api/projects/{projectId}/services", Auth: AuthSession, Action: authz.ProjectGet, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleViewer, Discloses: NoSecret},
	{Methods: post, Pattern: "/api/projects/{projectId}/databases", Trust: trustNone, Auth: AuthSession, Action: authz.DatabaseCreate, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Unbound: true, Note: "adds a database to a project by the project's own id (a database id is a 409); org owner or admin, the plan budget admits it, and a suspended org is refused in the service"},
	{Methods: del, Pattern: "/api/projects/{projectId}", Trust: trustNone, Auth: AuthSession, Action: authz.ProjectDelete, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Note: "deletes an empty project, or one created without a database together with its apps and sites (after the grace period, or delete now); keep_backups=false removes its service backups, otherwise they are held for 13 days before the purge"},
	{Methods: get, Pattern: "/api/orgs/{orgId}/retained-backups", Auth: AuthSession, Action: authz.BackupListRetained, Param: ParamOrg, Owner: OwnerOrgMembership, MinRole: roleAdmin, Discloses: NoSecret, Note: "service backups held for the org's deleted projects, owner or admin; the stored location is not shown; unmounted while project containers are off (EXC-944)"},
	{Methods: get, Pattern: "/api/orgs/{orgId}/retained-backups/{backupId}", Auth: AuthSession, Action: authz.BackupListRetained, Param: ParamOrg, Owner: OwnerOrgMembership, MinRole: roleAdmin, Discloses: NoSecret, Note: "one held backup of the org; another org's is a 404"},
	{Methods: post, Pattern: "/api/orgs/{orgId}/retained-backups/{backupId}/restore", Trust: trustNone, Auth: AuthSession, Action: authz.BackupRestoreRetained, Param: ParamOrg, Owner: OwnerOrgMembership, MinRole: roleAdmin, Unrestricted: true, Discloses: NoSecret, Note: "loads a held backup into a NEW database of its project; it is admitted like any added database, so a suspended org, no credit or a full plan refuse it; never overwrites anything (EXC-944)"},
	{Methods: post, Pattern: "/api/orgs/{orgId}/retained-backups/{backupId}/download-link", Trust: trustNone, Auth: AuthSession, Action: authz.BackupDownloadRetained, Param: ParamOrg, Owner: OwnerOrgMembership, MinRole: roleAdmin, Unrestricted: true, Discloses: Secret, Note: "a 15 minute link on our own host to the backup's file; audited, never cached (EXC-944, EXC-1136)"},
	{Methods: getHead, Pattern: "/storage/v1/object/held-backup/{orgId}/{backupId}", Auth: AuthPublic, Param: ParamOrg, Owner: OwnerSignedLink, Discloses: NoSecret, Note: "a held backup's download link: our own short-lived HMAC token names org, backup and expiry; the record is read again and any refusal is the same 404 (EXC-1136)"},
}
