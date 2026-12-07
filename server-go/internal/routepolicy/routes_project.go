package routepolicy

// provisionRows cover /api/provision and its per-project subtree. Every row
// below {projectId} is bound by RequireProjectAccess, so a caller the project
// is not visible to gets 404 before any role is considered.
var provisionRows = []Row{
	{Methods: get, Pattern: "/api/provision/", Auth: AuthSession, Owner: OwnerNone, Discloses: NoSecret, Note: "lists only the caller's own projects"},
	{Methods: post, Pattern: "/api/provision/", Trust: trustNone, Auth: AuthSession, Owner: OwnerNone, Unbound: true, Note: "tier admission decides whether the caller's org may provision"},
	{Methods: post, Pattern: "/api/provision/estimate", Trust: trustNone, Auth: AuthSession, Owner: OwnerNone},

	{Methods: get, Pattern: "/api/provision/{projectId}/", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleViewer, Discloses: NoSecret},
	{Methods: get, Pattern: "/api/provision/{projectId}/logs", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Note: "runtime logs can hold request data and secrets; developer, like build logs", Database: true, MySQL: true, Discloses: Secret},
	{Methods: get, Pattern: "/api/provision/{projectId}/maintenance-window", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleViewer, Database: true, Discloses: NoSecret},
	{Methods: put, Pattern: "/api/provision/{projectId}/maintenance-window", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Note: "opts the database in or out of the weekly patch updates and moves their window", Database: true},

	{Methods: del, Pattern: "/api/provision/{projectId}/", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Note: "stops the project and hard-deletes it after the grace period"},
	{Methods: post, Pattern: "/api/provision/{projectId}/deletion/cancel", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleOwner},
	{Methods: get, Pattern: "/api/provision/{projectId}/credentials", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Discloses: Secret, Note: "no password: host, port, user and a <password> template (EXC-759); with the flag off it still hands out the owner password", Database: true, MySQL: true},
	{Methods: post, Pattern: "/api/provision/{projectId}/credentials/rotate", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Database: true, MySQL: true},
	{Methods: get, Pattern: "/api/provision/{projectId}/documentdb/users/", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Discloses: NoSecret, Note: "names and roles only; a password is shown once, at create or rotate", Database: true},
	{Methods: post, Pattern: "/api/provision/{projectId}/documentdb/users/", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Note: "creates a Mongo-only login in the project's cluster", Database: true},
	{Methods: post, Pattern: "/api/provision/{projectId}/documentdb/users/{username}/rotate", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Database: true},
	{Methods: del, Pattern: "/api/provision/{projectId}/documentdb/users/{username}", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Database: true},
	{Methods: post, Pattern: "/api/provision/{projectId}/documentdb/realtime", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Note: "sets the project up for realtime; a single host's database restarts once only with confirmRestart", Database: true},
	{Methods: get, Pattern: "/api/provision/{projectId}/documentdb/collections/", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Discloses: NoSecret, Note: "the collections the project declared for its document API (EXC-930)", Database: true},
	{Methods: put, Pattern: "/api/provision/{projectId}/documentdb/collections/", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Note: "declares the collections the engine serves; the declaration is put into the project's engine record, and is refused with 422 while a saved permission would stop being valid (EXC-930)", Database: true},
	{Methods: patch, Pattern: "/api/provision/{projectId}/deletion-protection", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleOwner, Note: "turning it off is what makes a project deletable"},
	{Methods: post, Pattern: "/api/provision/{projectId}/backups/purge", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin},
	{Methods: post, Pattern: "/api/provision/{projectId}/pause", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Database: true, MySQL: true},
	{Methods: post, Pattern: "/api/provision/{projectId}/resume", Trust: trustExempt, TrustWhy: whyNeverRefusedForTrust, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Database: true, MySQL: true},
	{Methods: post, Pattern: "/api/provision/{projectId}/upgrade", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Note: "restarts the tenant database onto the newest patch of its own major", Database: true, MySQL: true},
	{Methods: get, Pattern: "/api/provision/{projectId}/replicas/", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleViewer, Database: true, Discloses: NoSecret, Note: "the database's read replicas, any member; unmounted while readreplicas is off (EXC-956)"},
	{Methods: post, Pattern: "/api/provision/{projectId}/replicas/", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Unbound: true, Database: true, Note: "admits a read replica in the source's org, never one a body names; refused while no builder is wired (EXC-956)"},
	{Methods: post, Pattern: "/api/provision/{projectId}/replicas/{replicaId}/promote", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Unbound: true, Database: true, Note: "claims the promotion of one replica of the source and answers 202 with a status URL; the promotion runs in the background, one way, never by itself; the source's Admin decides, never a project-bound token; unmounted while readreplicas is off (EXC-956)"},
	{Methods: get, Pattern: "/api/provision/{projectId}/replicas/{replicaId}/promotion", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleViewer, Database: true, Discloses: NoSecret, Note: "where a replica's promotion stands: pending, running, done or failed with a safe sentence; unmounted while readreplicas is off (EXC-956)"},
	{Methods: get, Pattern: "/api/provision/{projectId}/major-upgrade/", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleViewer, Database: true, MySQL: true, Discloses: NoSecret, Note: "versions offered, blockers and the latest run; blockers name databases and extensions, never data (EXC-668)"},
	{Methods: post, Pattern: "/api/provision/{projectId}/major-upgrade/", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Database: true, MySQLRefusal: "MySQL projects run MySQL 8.4 LTS, the newest version this platform supports", Note: "one-way: takes a backup, then stops the database and moves it to a newer Postgres major (EXC-668)"},
	{Methods: get, Pattern: "/api/provision/{projectId}/cluster", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleViewer, Discloses: NoSecret, Note: "the database's disk, size, plan and tunable settings; no secrets", Database: true},
	{Methods: post, Pattern: "/api/provision/{projectId}/read-login", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Note: "creates the read-only login of a project made before it existed and shows its password once (dbha, EXC-955)", Database: true, MySQL: true},
	{Methods: put, Pattern: "/api/provision/{projectId}/copies", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Note: "changes how many copies the database runs, one per node, up to its plan (dbha or planbudget, EXC-952, EXC-901)", Database: true},
	{Methods: post, Pattern: "/api/provision/{projectId}/storage", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Note: "grows the tenant database's disk, up to its plan", Database: true},
	{Methods: post, Pattern: "/api/provision/{projectId}/tier", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Note: "moves the tenant database onto its org's plan; only a platform admin changes the plan", Database: true, MySQL: true},
	{Methods: put, Pattern: "/api/provision/{projectId}/parameters", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Note: "allowlisted Postgres settings within the plan's bounds", Database: true},

	{Methods: post, Pattern: "/api/provision/{projectId}/retry", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Database: true, MySQL: true, Note: "builds the database of a failed, fully rolled-back project again, under its own id and namespace; flag failedretry (EXC-762)"},
	{Methods: post, Pattern: "/api/provision/{projectId}/database", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Note: "creates the database of a project made without one, as project creation does"},

	{Methods: get, Pattern: "/api/provision/{projectId}/metrics/current", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleViewer, Database: true, MySQL: true, Discloses: NoSecret},
	{Methods: get, Pattern: "/api/provision/{projectId}/metrics/history", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleViewer, Database: true, MySQL: true, Discloses: NoSecret},
	{Methods: get, Pattern: "/api/provision/{projectId}/performance/summary", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleViewer, Database: true, Discloses: NoSecret},
	{Methods: get, Pattern: "/api/provision/{projectId}/performance/top-queries", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleViewer, Database: true, Discloses: NoSecret},
	{Methods: get, Pattern: "/api/provision/{projectId}/performance/wait-events", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleViewer, Database: true, Discloses: NoSecret},
	{Methods: get, Pattern: "/api/provision/{projectId}/requests", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleViewer, Database: true, MySQL: true, Discloses: NoSecret, Note: "the project's own request counts, error counts and latency percentiles (EXC-656)"},
	{Methods: get, Pattern: "/api/provision/{projectId}/slow-queries/", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleViewer, Database: true, MySQL: true, Discloses: NoSecret, Note: "normalized statement text of the project's own roles only (EXC-654)"},
	{Methods: post, Pattern: "/api/provision/{projectId}/slow-queries/reset", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Database: true, MySQL: true},
	{Methods: post, Pattern: "/api/provision/{projectId}/slow-queries/enable", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Database: true, MySQL: true, Note: "restarts a Postgres database once to load pg_stat_statements"},

	{Methods: get, Pattern: "/api/provision/{projectId}/audit/config", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Database: true, Discloses: NoSecret},
	{Methods: get, Pattern: "/api/provision/{projectId}/audit/logs", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Database: true, Discloses: Secret},
	{Methods: post, Pattern: "/api/provision/{projectId}/audit/enable", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Note: "restarts the database to preload pgaudit", Database: true},
	{Methods: get, Pattern: "/api/provision/{projectId}/migrations/", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Database: true, MySQLRefusal: MySQLNoMigrations, Discloses: NoSecret},
	{Methods: post, Pattern: "/api/provision/{projectId}/migrations/", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Database: true, MySQLRefusal: MySQLNoMigrations},

	{Methods: get, Pattern: "/api/provision/{projectId}/advisors", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Discloses: NoSecret, Note: "read-only catalog checks; names permission rules, so the rung that reads them", Database: true, MySQL: true},
	{Methods: get, Pattern: "/api/provision/{projectId}/permissions/", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Capability: "policies:read", Discloses: NoSecret, Note: "the engine reads the whole permission set in one document", Database: true, MySQL: true},
	{Methods: put, Pattern: "/api/provision/{projectId}/permissions/tables/{table}/roles/{role}/{operation}", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Database: true, MySQL: true},
	{Methods: del, Pattern: "/api/provision/{projectId}/permissions/tables/{table}/roles/{role}/{operation}", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Database: true, MySQL: true},
	{Methods: post, Pattern: "/api/provision/{projectId}/tracked-functions/", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Note: "reads the function's live definition from the project database", Database: true, MySQLRefusal: MySQLNoTrackedFunctions},
	{Methods: del, Pattern: "/api/provision/{projectId}/tracked-functions/{function}", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Database: true, MySQLRefusal: MySQLNoTrackedFunctions},
	{Methods: put, Pattern: "/api/provision/{projectId}/function-permissions/{function}/roles/{role}", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Database: true, MySQLRefusal: MySQLNoTrackedFunctions},
	{Methods: del, Pattern: "/api/provision/{projectId}/function-permissions/{function}/roles/{role}", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Database: true, MySQLRefusal: MySQLNoTrackedFunctions},

	{Methods: post, Pattern: "/api/provision/{projectId}/backup/trigger", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Database: true, MySQL: true},
	{Methods: get, Pattern: "/api/provision/{projectId}/backup/list", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Database: true, Discloses: NoSecret, MySQL: true},
	{Methods: post, Pattern: "/api/provision/{projectId}/backup/restore", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Database: true, MySQL: true},
	{Methods: post, Pattern: "/api/provision/{projectId}/backup/copy", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Unbound: true, Database: true, MySQL: true, Note: "a new project in the source's organisation, from its backups (dbcopy, EXC-667)"},
	{Methods: get, Pattern: "/api/provision/{projectId}/backup/restore/{jobId}", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Discloses: NoSecret, Note: "the job is read as (projectId, jobId)", Database: true, MySQL: true},
	{Methods: get, Pattern: "/api/provision/{projectId}/backup/wal-lag", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Database: true, Discloses: NoSecret},
	{Methods: post, Pattern: "/api/provision/{projectId}/backup/schedule", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Database: true},
	{Methods: del, Pattern: "/api/provision/{projectId}/backup/schedule", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Database: true},

	{Methods: post, Pattern: "/api/provision/{projectId}/snapshot/export", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Note: "a snapshot is a whole-database dump", Database: true},
	{Methods: get, Pattern: "/api/provision/{projectId}/snapshot/export", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Note: "a snapshot is a whole-database dump", Database: true, Discloses: Secret},
}

// projectRows cover the /api/projects/{projectId}/* data-plane subtrees.
// Studio's DocumentDB document browser.
const (
	databasesRoute   = "/api/projects/{projectId}/documentdb/databases"
	collectionsRoute = databasesRoute + "/{database}/collections"
	collectionRoute  = collectionsRoute + "/{collection}"
	documentsRoute   = collectionRoute + "/documents"
	indexesRoute     = collectionRoute + "/indexes"
)

var projectRows = []Row{
	{Methods: get, Pattern: "/api/projects/{projectId}/info/", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleViewer, Capability: "projects:info:read", Discloses: NoSecret},
	{Methods: get, Pattern: "/api/projects/{projectId}/access/", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleViewer, Discloses: NoSecret, Note: "the caller's own role and what it allows (EXC-824)"},
	{Methods: get, Pattern: "/api/alerts/project/{projectId}/", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleViewer, Discloses: NoSecret},

	{Methods: get, Pattern: "/api/projects/{projectId}/functions/", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleViewer, Discloses: NoSecret},
	{Methods: get, Pattern: "/api/projects/{projectId}/functions/_metadata", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleViewer, Discloses: NoSecret},
	{Methods: get, Pattern: "/api/projects/{projectId}/functions/runtime/status", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleViewer, Discloses: NoSecret},
	{Methods: get, Pattern: "/api/projects/{projectId}/functions/{fnId}/", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleViewer, Discloses: NoSecret, Note: "the function is read as (projectId, fnId)"},
	{Methods: get, Pattern: "/api/projects/{projectId}/functions/{fnId}/logs", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Discloses: Secret, Note: "runtime logs; developer, like build logs"},
	{Methods: post, Pattern: "/api/projects/{projectId}/functions/", Trust: trustResolves, TrustWhy: whyFunctionCode, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper},
	{Methods: del, Pattern: "/api/projects/{projectId}/functions/{fnId}/", Trust: trustExempt, TrustWhy: whyFunctionNoNewReach, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper},
	{Methods: post, Pattern: "/api/projects/{projectId}/functions/{fnId}/invoke", Trust: trustResolves, TrustWhy: whyFunctionCode, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Note: "the studio's test-run path; end users invoke via /functions/v1"},
	{Methods: get, Pattern: "/api/projects/{projectId}/functions/secrets", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Discloses: NoSecret, Note: "function secrets hold third-party API keys"},
	{Methods: post, Pattern: "/api/projects/{projectId}/functions/secrets", Trust: trustExempt, TrustWhy: whyFunctionNoNewReach, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper},
	{Methods: del, Pattern: "/api/projects/{projectId}/functions/secrets/{key}", Trust: trustExempt, TrustWhy: whyFunctionNoNewReach, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper},
	{Methods: get, Pattern: "/api/projects/{projectId}/functions/egress", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Discloses: NoSecret},
	{Methods: put, Pattern: "/api/projects/{projectId}/functions/egress", Trust: trustResolves, TrustWhy: whyFunctionCode, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Note: "changes what deployed code may reach"},

	{Methods: post, Pattern: "/api/projects/{projectId}/schema/apply", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Database: true},
	{Methods: get, Pattern: "/api/projects/{projectId}/cors/", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Discloses: NoSecret, Note: "the allowlist decides which web apps may call the data plane"},
	{Methods: put, Pattern: "/api/projects/{projectId}/cors/", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper},
	{Methods: post, Pattern: "/api/projects/{projectId}/cors/origins", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Note: "adds one origin under the row lock; a concurrent edit is kept"},
	{Methods: del, Pattern: "/api/projects/{projectId}/cors/origins", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper},
	{Methods: get, Pattern: "/api/projects/{projectId}/db-endpoint/", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Discloses: NoSecret, Note: "reports the host, port and cluster CA a client needs; never the password", Database: true, MySQL: true},
	{Methods: put, Pattern: "/api/projects/{projectId}/db-endpoint/", Trust: trustExempt, TrustWhy: whyDatabasePort, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Note: "opening the database to the internet is an admin decision", Database: true, MySQL: true},
	{Methods: get, Pattern: "/api/projects/{projectId}/containers/metrics", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleViewer, Discloses: NoSecret, Note: "the project's own containers on a single host, never another's (EXC-670)"},
	{Methods: get, Pattern: "/api/projects/{projectId}/db-endpoint/allowed-sources/", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Discloses: NoSecret, Note: "who may reach the public port, and the caller's own address (dballowlist, EXC-665)", Database: true, MySQL: true},
	{Methods: put, Pattern: "/api/projects/{projectId}/db-endpoint/allowed-sources/", Trust: trustExempt, TrustWhy: whyDatabasePort, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Note: "who may reach the database from the internet is an admin decision; audited", Database: true, MySQL: true},
	{Methods: get, Pattern: dbEndpointBansPattern, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Discloses: NoSecret, Note: "the client addresses refused at the public port, who placed them and when they lapse (dbguard, EXC-923)", Database: true, MySQL: true},
	{Methods: post, Pattern: dbEndpointBansPattern, Trust: trustExempt, TrustWhy: whyDatabasePort, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Note: "refusing an address at the database's public port is an admin decision; audited", Database: true, MySQL: true},
	{Methods: del, Pattern: dbEndpointBansPattern, Trust: trustExempt, TrustWhy: whyDatabasePort, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Note: "lifts one ban, named in the cidr query parameter because a CIDR's slash does not fit a path segment; audited", Database: true, MySQL: true},
	{Methods: get, Pattern: "/api/projects/{projectId}/db-read-address/", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Discloses: NoSecret, Note: "the replicas' read-only address, internal and public; never the password (dbreadaddress, EXC-666)", Database: true, MySQL: true},
	{Methods: put, Pattern: "/api/projects/{projectId}/db-read-address/", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Note: "opening another port to the internet is an admin decision; audited", Database: true, MySQL: true},
	{Methods: get, Pattern: "/api/projects/{projectId}/metrics/", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleViewer, MetricsKey: true, Discloses: NoSecret, Note: "the project's own stored metrics in Prometheus text format, for its Grafana or Datadog (EXC-657)"},
	{Methods: get, Pattern: "/api/projects/{projectId}/log-drains/", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Discloses: NoSecret, Note: "destinations and delivery state; the API key or header value is write-only (EXC-658)"},
	{Methods: post, Pattern: "/api/projects/{projectId}/log-drains/", Trust: trustExempt, TrustWhy: whyLogDrain, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Note: "sends the project's logs off the platform; the key goes to the vault"},
	{Methods: patch, Pattern: "/api/projects/{projectId}/log-drains/{drainId}", Trust: trustExempt, TrustWhy: whyLogDrain, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Note: "the drain is read as (projectId, drainId)"},
	{Methods: del, Pattern: "/api/projects/{projectId}/log-drains/{drainId}", Trust: trustExempt, TrustWhy: whyLogDrain, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Note: "the drain is read as (projectId, drainId)"},
	{Methods: get, Pattern: "/api/projects/{projectId}/metrics-keys/", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Discloses: NoSecret, Note: "names and prefixes only; a key is shown once, on create"},
	{Methods: post, Pattern: "/api/projects/{projectId}/metrics-keys/", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Note: "mints a PAT holding only metrics:read, bound to this project; kept only as its SHA-256"},
	{Methods: del, Pattern: "/api/projects/{projectId}/metrics-keys/{keyId}", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Note: "revokes only a metrics key bound to this project"},
	{Methods: get, Pattern: "/api/projects/{projectId}/sdk-keys/", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, Discloses: NoSecret, Note: "prefixes and dates only; the key itself is shown once, at creation"},
	{Methods: post, Pattern: "/api/projects/{projectId}/sdk-keys/", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Note: "a publishable key is Developer; a secret (service-role) key is refused below Admin by the handler; relayed to auth with the control plane's own short key-admin token"},
	{Methods: del, Pattern: "/api/projects/{projectId}/sdk-keys/{keyId}", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Note: "a publishable key is Developer; revoking a secret (service-role) key is refused below Admin by the handler"},
	{Methods: get, Pattern: "/api/projects/{projectId}/ai-activity/", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Discloses: NoSecret, Note: "MCP calls of the project; the revoke id is a token hash, shown for the caller's own tokens, or every member's to an org owner or admin"},
	{Methods: del, Pattern: "/api/projects/{projectId}/ai-activity/tokens/{tokenHash}", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Note: "only a token the project's feed shows; another member's needs org owner or admin, checked in the handler"},
	{Methods: get, Pattern: "/api/projects/{projectId}/end-users/", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Discloses: NoSecret, Note: "end users' emails and roles, read from auth with a user-admin token naming the caller"},
	{Methods: get, Pattern: "/api/projects/{projectId}/end-users/{userId}", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Discloses: NoSecret, Note: "one end user's email, name and metadata, read from auth with a user-admin token (authuser)"},
	{Methods: patch, Pattern: "/api/projects/{projectId}/end-users/{userId}", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Note: "app/user metadata and full name; audited by field name, never value (authuser)"},
	{Methods: del, Pattern: "/api/projects/{projectId}/end-users/{userId}", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Note: "deletes the account in auth; audited (authuser)"},
	{Methods: del, Pattern: "/api/projects/{projectId}/end-users/{userId}/factors", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Note: "removes the account's MFA factors and recovery codes in auth and ends its sessions; audited (authmfa)"},
	{Methods: put, Pattern: "/api/projects/{projectId}/end-users/{userId}/role", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Note: "sets what an end user may run as; audited whether auth accepts or refuses"},
	{Methods: get, Pattern: "/api/projects/{projectId}/auth-settings/", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Discloses: NoSecret},
	{Methods: put, Pattern: "/api/projects/{projectId}/auth-settings/", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Note: "Admin while the authoauth, authotp or authguest flag is on (the redirect list decides where sign-in codes and links go), Developer while all are off"},
	{Methods: put, Pattern: "/api/projects/{projectId}/auth-settings/guest-captcha", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Note: "writes the guest Turnstile secret to the vault (authguest, EXC-662)"},
	{Methods: put, Pattern: "/api/projects/{projectId}/auth-settings/mfa", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Note: "switches end-user MFA; creates the project's MFA key in the vault if absent, never replaces it (authmfa, EXC-662)"},
	{Methods: del, Pattern: "/api/projects/{projectId}/auth-settings/guest-captcha", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Note: "removes the guest Turnstile secret from the vault"},
	{Methods: get, Pattern: "/api/projects/{projectId}/auth-providers/", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Discloses: NoSecret, Note: "end-user sign-in providers and their callback URLs; the client secret is write-only (EXC-662)"},
	{Methods: put, Pattern: "/api/projects/{projectId}/auth-providers/{provider}", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Note: "writes the provider's client secret to the vault (ADR 0022)"},
	{Methods: del, Pattern: "/api/projects/{projectId}/auth-providers/{provider}", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Note: "removes the provider's client secret from the vault and its row"},
	{Methods: get, Pattern: "/api/projects/{projectId}/auth-hooks/", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Discloses: Secret, Note: "each hook's switch and host and whether the signing secret is set; an Admin also gets each full URL, which may carry the receiver's token; the signing secret is shown only once, on generate (authhooks, EXC-662)"},
	{Methods: put, Pattern: "/api/projects/{projectId}/auth-hooks/{hook}", Trust: trustExempt, TrustWhy: whyAuthHook, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Note: "points the auth service at the project's own endpoint; audited (host only)"},
	{Methods: post, Pattern: "/api/projects/{projectId}/auth-hooks/secret", Trust: trustExempt, TrustWhy: whyAuthHook, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Note: "generates the hook signing secret into the vault and answers it once; audited without the value"},
	{Methods: del, Pattern: "/api/projects/{projectId}/auth-hooks/secret", Trust: trustExempt, TrustWhy: whyAuthHook, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Note: "switches every hook off, then removes the signing secret from the vault"},

	{Methods: get, Pattern: "/api/projects/{projectId}/realtime/tables", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleViewer, Database: true, MySQLRefusal: mysqlNoRealtime, Discloses: NoSecret},
	{Methods: put, Pattern: "/api/projects/{projectId}/realtime/tables/{schema}/{table}", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Note: "alters the database publication", Database: true, MySQLRefusal: mysqlNoRealtime},
	{Methods: del, Pattern: "/api/projects/{projectId}/realtime/tables/{schema}/{table}", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Database: true, MySQLRefusal: mysqlNoRealtime},
	{Methods: post, Pattern: "/api/projects/{projectId}/realtime/enable-all", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Database: true, MySQLRefusal: mysqlNoRealtime},
	{Methods: post, Pattern: "/api/projects/{projectId}/realtime/disable-all", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Database: true, MySQLRefusal: mysqlNoRealtime},

	{Methods: get, Pattern: databasesRoute, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleViewer, Database: true, Discloses: NoSecret},
	{Methods: get, Pattern: collectionsRoute, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleViewer, Database: true, Discloses: NoSecret},
	{Methods: post, Pattern: collectionsRoute, Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Database: true},
	{Methods: del, Pattern: collectionRoute + "/", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Note: "drops the collection and every document in it", Database: true},
	{Methods: get, Pattern: documentsRoute, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleViewer, Database: true, Discloses: NoSecret},
	{Methods: post, Pattern: documentsRoute, Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Database: true},
	{Methods: put, Pattern: documentsRoute, Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Database: true},
	{Methods: patch, Pattern: documentsRoute, Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Database: true},
	{Methods: del, Pattern: documentsRoute, Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Database: true},
	{Methods: get, Pattern: collectionRoute + "/count", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleViewer, Database: true, Discloses: NoSecret},
	{Methods: get, Pattern: collectionRoute + "/sample", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleViewer, Database: true, Discloses: NoSecret},
	{Methods: get, Pattern: indexesRoute, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleViewer, Database: true, Discloses: NoSecret},
	{Methods: post, Pattern: indexesRoute, Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Database: true},
	{Methods: del, Pattern: collectionRoute + "/indexes/{index}", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Database: true},

	{Methods: get, Pattern: "/api/projects/{projectId}/storage/buckets", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleViewer, Discloses: NoSecret},
	{Methods: get, Pattern: "/api/projects/{projectId}/storage/buckets/{bucket}/objects", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleViewer, Discloses: NoSecret},
	{Methods: get, Pattern: "/api/projects/{projectId}/storage/buckets/{bucket}/objects/*", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleViewer, Discloses: NoSecret},
	{Methods: get, Pattern: "/api/projects/{projectId}/storage/buckets/{bucket}/download-url/*", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleViewer, Discloses: NoSecret},
	{Methods: post, Pattern: "/api/projects/{projectId}/storage/buckets", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper},
	{Methods: del, Pattern: "/api/projects/{projectId}/storage/buckets/{bucket}", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Note: "destroys the bucket and every object in it — the same rung as DROP TABLE"},
	{Methods: post, Pattern: "/api/projects/{projectId}/storage/buckets/{bucket}/upload-url", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper},
	{Methods: post, Pattern: "/api/projects/{projectId}/storage/buckets/{bucket}/confirm-upload", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper},
	{Methods: del, Pattern: "/api/projects/{projectId}/storage/buckets/{bucket}/objects/*", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper},
	{Methods: put, Pattern: "/api/projects/{projectId}/storage/buckets/{bucket}/access", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper, Note: "decides what the project's app users may do in the bucket"},
	// S3 access keys (EXC-630): ids, scopes and dates only; the secret is in the create answer alone.
	{Methods: get, Pattern: "/api/projects/{projectId}/storage/s3-keys", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleViewer, Discloses: NoSecret, Note: "access key ids, scopes and dates; never a secret"},
	{Methods: post, Pattern: "/api/projects/{projectId}/storage/s3-keys", Trust: trustExempt, TrustWhy: whyS3Keys, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Note: "issues a credential for the project's buckets; the secret is answered once"},
	{Methods: del, Pattern: "/api/projects/{projectId}/storage/s3-keys/{keyId}", Trust: trustExempt, TrustWhy: whyS3Keys, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin},

	// tus mounts every method on two patterns. HEAD reports an upload's
	// offset (a read); everything else creates, appends to or terminates an
	// upload, so it lands on the authoring rung with the rest of storage.
	{Methods: tusReads, Pattern: "/api/projects/{projectId}/storage/tus", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleViewer, Discloses: NoSecret},
	{Methods: tusWrites, Pattern: "/api/projects/{projectId}/storage/tus", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper},
	{Methods: tusReads, Pattern: "/api/projects/{projectId}/storage/tus/*", Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleViewer, Discloses: NoSecret},
	{Methods: tusWrites, Pattern: "/api/projects/{projectId}/storage/tus/*", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleDeveloper},
}

// runtimeRows are the surfaces no studio credential reaches: end-user function
// invocation, the Deno runtime's callbacks, the public object fast-path and
// the service-only mail relay.
var runtimeRows = []Row{
	{Methods: get, Pattern: "/storage/v1/object/public/{projectId}/{bucket}/*", Auth: AuthPublic, Param: ParamProject, Owner: OwnerBucketVisibility, Discloses: NoSecret, Note: "serves only buckets the tenant marked public"},
	{Methods: anyVerb, Pattern: "/functions/v1/{projectId}/http/*", Trust: trustExempt, TrustWhy: whyInvokeDeployedFunction, Auth: AuthFunctionJWT, Param: ParamProject, Owner: OwnerFunctionAudience, Discloses: NoSecret},
	{Methods: anyVerb, Pattern: "/functions/v1/{projectId}/{fnId}", Trust: trustExempt, TrustWhy: whyInvokeDeployedFunction, Auth: AuthFunctionJWT, Param: ParamProject, Owner: OwnerFunctionAudience, Discloses: NoSecret},
	// App users reach a bucket through its access rule (EXC-560).
	{Methods: post, Pattern: "/storage/v1/{projectId}/buckets/{bucket}/upload-url", Trust: trustNone, Auth: AuthFunctionJWT, Param: ParamProject, Owner: OwnerBucketAccess},
	{Methods: post, Pattern: "/storage/v1/{projectId}/buckets/{bucket}/confirm-upload", Trust: trustNone, Auth: AuthFunctionJWT, Param: ParamProject, Owner: OwnerBucketAccess},
	{Methods: get, Pattern: "/storage/v1/{projectId}/buckets/{bucket}/objects", Auth: AuthFunctionJWT, Param: ParamProject, Owner: OwnerBucketAccess, Discloses: NoSecret},
	{Methods: get, Pattern: "/storage/v1/{projectId}/buckets/{bucket}/download-url/*", Auth: AuthFunctionJWT, Param: ParamProject, Owner: OwnerBucketAccess, Discloses: NoSecret},
	{Methods: del, Pattern: "/storage/v1/{projectId}/buckets/{bucket}/objects/*", Trust: trustNone, Auth: AuthFunctionJWT, Param: ParamProject, Owner: OwnerBucketAccess},

	{Methods: getPost, Pattern: "/internal/registry/token", Trust: trustNone, Auth: AuthRegistryPull, Owner: OwnerPullCredential, Discloses: NoSecret, Note: "the internal registry's token service: a 2-minute pull token on the credential's own project, never to a platform token (EXC-540)"},
	{Methods: post, Pattern: "/api/projects/{projectId}/internal-registry/pull-credential/rotate", Trust: trustNone, Auth: AuthSession, Param: ParamProject, Owner: OwnerProjectAccess, MinRole: roleAdmin, Note: "retires the project's pull password and rewrites every running app's pull secret with the new one (EXC-540)"},
	{Methods: post, Pattern: "/internal/log-forwarder/pull", Trust: trustNone, Auth: AuthForwarderToken, Owner: OwnerForwarderToken, Note: "hands the forwarder pod due batches with their destination keys (EXC-658)"},
	{Methods: post, Pattern: "/internal/log-forwarder/ack", Trust: trustNone, Auth: AuthForwarderToken, Owner: OwnerForwarderToken, Note: "moves a drain's cursor only from where it was handed out"},
	{Methods: post, Pattern: "/internal/runtime/functions/{fnId}/metadata", Trust: trustExempt, TrustWhy: "runtime token call, not an owner action", Auth: AuthRuntimeToken, Owner: OwnerRuntimeSecret, Note: "the project is named in the BODY, not the path, and the token must match that project's derived secret"},
	{Methods: post, Pattern: "/internal/invoke/{projectId}/{fnId}", Trust: trustNone, Auth: AuthRuntimeToken, Param: ParamProject, Owner: OwnerRuntimeSecret},
	{Methods: post, Pattern: "/internal/runtime/projects/{projectId}/scheduler", Trust: trustExempt, TrustWhy: whySchedulerRuntime, Auth: AuthRuntimeToken, Param: ParamProject, Owner: OwnerRuntimeSecret, Note: "ctx.scheduler; written as the scheduler login, never the project's own"},
	{Methods: post, Pattern: "/internal/storage/{projectId}/upload-url", Trust: trustNone, Auth: AuthRuntimeToken, Param: ParamProject, Owner: OwnerRuntimeSecret},
	{Methods: post, Pattern: "/internal/storage/{projectId}/confirm-upload", Trust: trustNone, Auth: AuthRuntimeToken, Param: ParamProject, Owner: OwnerRuntimeSecret},
	{Methods: post, Pattern: "/internal/storage/{projectId}/download-url", Trust: trustNone, Auth: AuthRuntimeToken, Param: ParamProject, Owner: OwnerRuntimeSecret},
	{Methods: get, Pattern: "/internal/storage/{projectId}/metadata/{storageId}", Auth: AuthRuntimeToken, Param: ParamProject, Owner: OwnerRuntimeSecret, Discloses: NoSecret},
	{Methods: del, Pattern: "/internal/storage/{projectId}/{storageId}", Trust: trustNone, Auth: AuthRuntimeToken, Param: ParamProject, Owner: OwnerRuntimeSecret},

	{Methods: post, Pattern: "/internal/email/send", Trust: trustNone, Auth: AuthSession, Owner: OwnerNone, Capability: "email:send", ServiceOnly: true, Note: "the auth service has no mail SDK of its own; a studio session is refused"},
}

// dbEndpointBansPattern is the one path the blocked-address rows share (EXC-923).
const dbEndpointBansPattern = "/api/projects/{projectId}/db-endpoint/bans/"
