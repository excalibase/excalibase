package routepolicy

// containerRows cover the project container API (EXC-764 P4), behind
// FEATURE_PROJECTCONTAINERS. A {projectId} here may be a container id or the id
// of one of its databases.
var containerRows = []Row{
	{Methods: get, Pattern: "/api/projects", Auth: AuthSession, Owner: OwnerNone, Discloses: NoSecret, Note: "lists the containers of the caller's own orgs"},
	{Methods: post, Pattern: "/api/projects", Trust: trustNone, Auth: AuthSession, Owner: OwnerNone, Unbound: true, Note: "creates an empty project; the handler needs the create-project right in the org and a free slot"},
	{Methods: get, Pattern: "/api/projects/{projectId}/services", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleViewer, Discloses: NoSecret},
	{Methods: del, Pattern: "/api/projects/{projectId}", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Note: "deletes a project that holds no service; keep_backups=false removes its service backups, otherwise they are held for 14 days before the purge"},
}
