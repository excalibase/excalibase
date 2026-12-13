package mcpserver

import (
	"context"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
)

// offeredTools is the whole catalogue. A tool added or removed changes this
// list on purpose: the endpoint is built for coding, and every addition is a
// decision about what an AI tool may do with a person's credential.
var offeredTools = []string{
	"abort_deploy", "add_app_domain", "add_cors_origin", "add_site_domain", "apply_migration", "check_schema_change", "check_site_domain", "connect_site_repo", "create_app", "create_publishable_key", "create_storage_bucket", "create_site", "delete_app", "delete_function", "delete_function_secret", "delete_shared_variable", "delete_site_variable",
	"delete_site", "deploy_app", "deploy_function", "deploy_site", "describe_table", "disconnect_app_repo", "disconnect_site_repo", "execute_sql", "generate_typescript_types", "get_auth_settings", "get_ci_snippet",
	"get_database_info", "get_db_endpoint", "get_deploy_status", "get_dockerfile_template", "get_graphql_schema", "get_logs", "get_metrics", "get_project_info",
	"list_alerts", "list_app_domains", "list_apps", "list_cors_origins", "list_function_secrets", "list_functions", "list_migrations", "list_permissions", "list_projects",
	"list_shared_variables", "list_site_build_secrets", "list_site_builds", "list_site_deploys", "list_site_domains", "list_site_variables", "list_sites", "list_templates", "list_storage_buckets", "list_storage_objects", "list_tables", "rebuild_site", "redeploy_app", "remove_app_domain", "remove_cors_origin", "remove_site_domain", "revoke_publishable_key", "rollback_site", "set_app_secret", "set_db_function_permission", "set_function_outbound_hosts",
	"get_advisors", "get_request_metrics", "get_slow_queries", "set_bucket_access", "set_function_secret", "set_permission", "set_shared_variable", "set_site_variable", "set_realtime", "test_api_request", "test_auth_flow", "track_db_function", "update_app", "verify_app_domain",
}

// heldBackupToolNames are the only tools whose names say backup or restore (EXC-944): they list what an org holds and load
// it into a NEW database, never over an existing one, and no tool hands out a download link.
var heldBackupToolNames = map[string]bool{"list_held_backups": true, "restore_held_backup": true}

// allowedRoutes is every route a tool may call. Anything else is refused by
// TestNoToolLeavesItsAllowedRoutes, so a new call is a visible decision.
// test_api_request also calls the project's own data API, as anon (a
// publishable key) or as one of its signed-in end users (that user's own
// access token), so it holds no more than the page would (tools_probe_test.go).
var allowedRoutes = []*regexp.Regexp{
	// What the caller may do on the project, read before a destructive tool asks for its confirmation (EXC-824).
	regexp.MustCompile(`^GET /api/projects/[^/]+/access/$`),
	regexp.MustCompile(`^GET /api/provision/$`),
	// Policies and service accounts of an organization (EXC-980), behind iam: every change asks twice in the tool.
	regexp.MustCompile(`^(GET|POST) /api/orgs/[^/]+/iam/(policies|service-accounts)/$`),
	regexp.MustCompile(`^(GET|PUT|DELETE) /api/orgs/[^/]+/iam/(policies|service-accounts)/[^/]+$`),
	regexp.MustCompile(`^POST /api/orgs/[^/]+/iam/service-accounts/[^/]+/(disable|enable)$`),
	regexp.MustCompile(`^(GET|POST) /api/orgs/[^/]+/iam/service-accounts/[^/]+/(keys|policies)/$`),
	regexp.MustCompile(`^DELETE /api/orgs/[^/]+/iam/service-accounts/[^/]+/(keys|policies)/[^/]+(\?scope=[^&]+)?$`),
	// Project containers (EXC-943), behind projectcontainers: list them, list their services, add a database. Never create or delete one.
	regexp.MustCompile(`^GET /api/projects$`),
	regexp.MustCompile(`^GET /api/projects/prj-[a-z2-7]{12}/services$`),
	regexp.MustCompile(`^POST /api/projects/prj-[a-z2-7]{12}/databases$`),
	// Held backups of an org's removed databases (EXC-944), behind projectcontainers: list them and restore one into a NEW database. The download link is never a tool.
	regexp.MustCompile(`^GET /api/orgs/[^/]+/retained-backups$`),
	regexp.MustCompile(`^POST /api/orgs/[^/]+/retained-backups/[^/]+/restore$`),
	// How many copies a database runs, behind dbha; removing copies needs the caller's consent in the tool (EXC-952).
	regexp.MustCompile(`^PUT /api/provision/[^/]+/copies$`),
	regexp.MustCompile(`^PUT /api/provision/[^/]+/serverless$`),
	// The project's row, read for its database engine (EXC-619).
	regexp.MustCompile(`^GET /api/provision/[^/]+$`),
	regexp.MustCompile(`^GET /api/projects/[^/]+/info/$`),
	// Publishable SDK keys only: they ship inside client apps and grant what
	// the anon role grants. Secret keys and personal access tokens stay out.
	regexp.MustCompile(`^(GET|POST) /api/projects/[^/]+/sdk-keys/$`),
	// Revoking a publishable key; the tool lists first and refuses any other type.
	regexp.MustCompile(`^DELETE /api/projects/[^/]+/sdk-keys/[0-9]+$`),
	// The built-in templates and what each costs this plan; deploying one hands back generated credentials once, so it stays in Studio.
	regexp.MustCompile(`^GET /api/projects/[^/]+/app-templates/$`),
	// Listing a database's read replicas and promoting one by hand (EXC-956); the tool describes the one-way step first.
	regexp.MustCompile(`^(GET /api/provision/[^/]+/replicas/|GET /api/provision/[^/]+/replicas/[^/]+/promotion|POST /api/provision/[^/]+/replicas/[^/]+/promote)$`),
	regexp.MustCompile(`^GET /api/schema/[^/]+/(tables|relationships)(\?.*)?$`),
	regexp.MustCompile(`^GET /api/schema/[^/]+/tables/[^/]+/(columns|indexes|checks)(\?.*)?$`),
	regexp.MustCompile(`^(GET|POST) /api/schema/[^/]+/query(\?.*)?$`),
	// What structured schema changes would break in the API: reads the catalogue, runs nothing (EXC-972).
	regexp.MustCompile(`^POST /api/schema/[^/]+/api-impact(\?.*)?$`),
	// Batched backfills of the project's own table (EXC-935): start, read, stop and continue one.
	regexp.MustCompile(`^(GET|POST) /api/schema/[^/]+/backfills(/[^/]+(/(stop|continue))?)?$`),
	regexp.MustCompile(`^(GET|POST) /api/provision/[^/]+/migrations/(pending)?$`),
	regexp.MustCompile(`^GET /api/provision/[^/]+/permissions/$`),
	regexp.MustCompile(`^(PUT|DELETE) /api/provision/[^/]+/permissions/tables/[^/]+/roles/[^/]+/[^/]+$`),
	regexp.MustCompile(`^GET /api/provision/[^/]+/logs(\?.*)?$`),
	// Normalized statement statistics; reset and turning them on stay in Studio (EXC-654).
	regexp.MustCompile(`^GET /api/provision/[^/]+/slow-queries/(\?.*)?$`),
	// What the database is doing now; cancelling stays in Studio, never over MCP (EXC-739).
	regexp.MustCompile(`^GET /api/provision/[^/]+/activity/$`),
	// Read-only checks of the project's catalog and permissions (EXC-655).
	regexp.MustCompile(`^GET /api/provision/[^/]+/advisors$`),
	// Monitoring reads (EXC-633/656): request charts, CPU and memory, the project's alerts, the database's size and plan.
	regexp.MustCompile(`^GET /api/provision/[^/]+/(requests(\?.*)?|metrics/current|metrics/history(\?.*)?|cluster)$`),
	// The project's own containers on a single host (EXC-670).
	regexp.MustCompile(`^GET /api/projects/[^/]+/containers/metrics(\?.*)?$`),
	regexp.MustCompile(`^GET /api/alerts/project/[^/]+/$`),
	// How end users may sign in, read only; every write, and the provider secrets, stay in Studio (ADR 0037).
	regexp.MustCompile(`^GET /api/projects/[^/]+/(auth-settings|auth-providers)/$`),
	// Where to connect: host, port, certificate and connection strings without the password (EXC-666).
	regexp.MustCompile(`^GET /api/projects/[^/]+/(db-endpoint|db-read-address)/$`),
	regexp.MustCompile(`^(GET|POST) /api/projects/[^/]+/functions/$`),
	regexp.MustCompile(`^DELETE /api/projects/[^/]+/functions/[^/]+/$`),
	// Which outside hosts the project's functions may reach.
	regexp.MustCompile(`^(GET|PUT) /api/projects/[^/]+/functions/egress$`),
	regexp.MustCompile(`^GET /api/projects/[^/]+/realtime/tables$`),
	regexp.MustCompile(`^(PUT|DELETE) /api/projects/[^/]+/realtime/tables/[^/]+/[^/]+$`),
	// Serving a database function through the API, and who may call it.
	regexp.MustCompile(`^POST /api/provision/[^/]+/tracked-functions/$`),
	regexp.MustCompile(`^DELETE /api/provision/[^/]+/tracked-functions/[^/]+$`),
	regexp.MustCompile(`^(PUT|DELETE) /api/provision/[^/]+/function-permissions/[^/]+/roles/[^/]+$`),
	regexp.MustCompile(`^(GET|POST) /api/projects/[^/]+/functions/secrets$`),
	// Secret names and removal; a value is written and never read.
	regexp.MustCompile(`^DELETE /api/projects/[^/]+/functions/secrets/[^/]+$`),
	// A test run of one function, with no sign-in of its own; the answer is the function's.
	regexp.MustCompile(`^POST /api/projects/[^/]+/functions/[^/]+/invoke$`),
	// Whether the runtime is up, read after a secret is deleted (the redeploy that follows is not reported).
	regexp.MustCompile(`^GET /api/projects/[^/]+/functions/runtime/status$`),
	regexp.MustCompile(`^GET /api/projects/[^/]+/functions/[^/]+/logs(\?.*)?$`),
	regexp.MustCompile(`^(GET|POST) /api/projects/[^/]+/apps/$`),
	regexp.MustCompile(`^(PATCH|DELETE) /api/projects/[^/]+/apps/[^/]+/$`),
	// A secret variable's value is written to the vault and never read back; no route returns one.
	regexp.MustCompile(`^PUT /api/projects/[^/]+/apps/[^/]+/secrets/[^/]+$`),
	regexp.MustCompile(`^POST /api/projects/[^/]+/apps/[^/]+/deploys/[^/]+/redeploy$`),
	// Switching traffic back to the standby copies of a blue-green deploy: nothing is deployed or deleted.
	regexp.MustCompile(`^POST /api/projects/[^/]+/apps/[^/]+/switch-back$`),
	regexp.MustCompile(`^POST /api/projects/[^/]+/apps/[^/]+/deploys/[^/]+/(promote|abort)$`),
	// Custom domains of an app: the user adds the CNAME, the platform checks it.
	regexp.MustCompile(`^(GET|POST) /api/projects/[^/]+/apps/[^/]+/domains/$`),
	regexp.MustCompile(`^POST /api/projects/[^/]+/apps/[^/]+/domains/[^/]+/verify$`),
	regexp.MustCompile(`^DELETE /api/projects/[^/]+/apps/[^/]+/domains/[^/]+$`),
	// Git builds of apps (EXC-547, appgitbuilds): connect, rebuild and read builds; the GitHub sign-in happens in Studio only.
	regexp.MustCompile(`^(GET|PUT|DELETE) /api/projects/[^/]+/apps/[^/]+/git$`),
	regexp.MustCompile(`^GET /api/projects/[^/]+/apps/[^/]+/builds(/[^/]+)?$`),
	regexp.MustCompile(`^POST /api/projects/[^/]+/apps/[^/]+/builds$`),
	// Names of the registries with a saved login; never a username or password.
	regexp.MustCompile(`^GET /api/projects/[^/]+/registry-credentials/$`),
	// Whether the project's apps may reach each other (the route asks for admin to change it).
	regexp.MustCompile(`^(GET|PUT) /api/projects/[^/]+/app-network/$`),
	// The allowlist is read whole and edited one origin at a time; the
	// wildcard is never set through MCP.
	regexp.MustCompile(`^GET /api/projects/[^/]+/cors/$`),
	// Shared variables: names are read (the tool drops any value); a value is written and never read back (EXC-868).
	regexp.MustCompile(`^GET /api/projects/[^/]+/shared-variables/$`),
	regexp.MustCompile(`^(PUT|DELETE) /api/projects/[^/]+/shared-variables/[^/]+$`),
	regexp.MustCompile(`^(POST|DELETE) /api/projects/[^/]+/cors/origins(\?.*)?$`),
	regexp.MustCompile(`^(GET|PUT) /api/projects/[^/]+/db-endpoint/allowed-sources/$`),
	// Blocked addresses are read here; placing and lifting one stays in Studio (EXC-923).
	regexp.MustCompile(`^GET /api/projects/[^/]+/db-endpoint/bans/$`),
	regexp.MustCompile(`^GET /api/projects/[^/]+/apps/[^/]+/certificate$`),
	regexp.MustCompile(`^GET /api/projects/[^/]+/apps/[^/]+/$`),
	regexp.MustCompile(`^POST /api/projects/[^/]+/apps/[^/]+/deploy$`),
	regexp.MustCompile(`^GET /api/projects/[^/]+/apps/[^/]+/(deploys|deploys/[^/]+|logs)(\?.*)?$`),
	// Sites (EXC-353): the build output goes up as the deploy body; routing settings stay in Studio.
	regexp.MustCompile(`^(GET|POST) /api/projects/[^/]+/sites/$`),
	regexp.MustCompile(`^(GET|DELETE) /api/projects/[^/]+/sites/[^/]+/$`),
	regexp.MustCompile(`^POST /api/projects/[^/]+/sites/[^/]+/deploy(\?label=[^&]*)?$`),
	regexp.MustCompile(`^GET /api/projects/[^/]+/sites/[^/]+/deploys$`),
	regexp.MustCompile(`^POST /api/projects/[^/]+/sites/[^/]+/deploys/[^/]+/rollback$`),
	// Custom domains (EXC-614): add, check and remove; never the zone or its fallback origin.
	regexp.MustCompile(`^(GET|POST) /api/projects/[^/]+/sites/[^/]+/domains$`),
	regexp.MustCompile(`^POST /api/projects/[^/]+/sites/[^/]+/domains/[^/]+/refresh$`),
	regexp.MustCompile(`^DELETE /api/projects/[^/]+/sites/[^/]+/domains/[^/]+$`),
	// A server site's variables (EXC-991): read as written, set and removed one at a time; the whole-set PUT stays out.
	regexp.MustCompile(`^GET /api/projects/[^/]+/sites/[^/]+/env$`),
	regexp.MustCompile(`^(PUT|DELETE) /api/projects/[^/]+/sites/[^/]+/env/[^/]+$`),
	// Git builds (EXC-354): connect a repository and read builds; the GitHub sign-in happens in Studio only.
	regexp.MustCompile(`^(GET|PUT|DELETE) /api/projects/[^/]+/sites/[^/]+/git$`),
	regexp.MustCompile(`^GET /api/projects/[^/]+/sites/[^/]+/builds(/[^/]+)?$`),
	// Rebuild the connected branch's head now; the names of the secrets builds may read, never their values.
	regexp.MustCompile(`^POST /api/projects/[^/]+/sites/[^/]+/builds$`),
	regexp.MustCompile(`^GET /api/projects/[^/]+/sites/build-secrets$`),
	// S3 access keys (EXC-630): listed and revoked. Issuing one is a credential
	// mint, which ADR 0037 keeps in Studio.
	regexp.MustCompile(`^GET /api/projects/[^/]+/storage/s3-keys$`),
	regexp.MustCompile(`^DELETE /api/projects/[^/]+/storage/s3-keys/[^/]+$`),
	// Buckets: read, create and set who may use them; objects are listed, never read or written (upload and download stay out).
	regexp.MustCompile(`^(GET|POST) /api/projects/[^/]+/storage/buckets$`),
	regexp.MustCompile(`^GET /api/projects/[^/]+/storage/buckets/[^/]+/objects(\?.*)?$`),
	regexp.MustCompile(`^PUT /api/projects/[^/]+/storage/buckets/[^/]+/access$`),
	// Previews (EXC-660): list, mode and removal; the Admin's opt-ins stay in Studio.
	regexp.MustCompile(`^GET /api/projects/[^/]+/sites/[^/]+/previews$`),
	regexp.MustCompile(`^PUT /api/projects/[^/]+/sites/[^/]+/previews/mode$`),
	regexp.MustCompile(`^DELETE /api/projects/[^/]+/sites/[^/]+/previews/[^/]+$`),
	regexp.MustCompile(`^GET /api/projects/[^/]+/apps/[^/]+/previews$`),
	regexp.MustCompile(`^PUT /api/projects/[^/]+/apps/[^/]+/previews/mode$`),
	regexp.MustCompile(`^DELETE /api/projects/[^/]+/apps/[^/]+/previews/[^/]+$`),
}

// orgIAMRoute is the one part of /api/orgs a tool may reach (EXC-980): an organization's policies and service
// accounts. It must still match allowedRoutes, which name no members route.
var orgIAMRoute = regexp.MustCompile(`^[A-Z]+ /api/orgs/[^/]+/iam/(policies|service-accounts)/`)

// heldBackupRoute is the one backup route a tool may reach (EXC-944, decided by the owner's brief against ADR 0037's rule): list what an
// org holds, and load one into a NEW database. No download link, no overwrite, no purge, no in-place restore.
var heldBackupRoute = regexp.MustCompile(`^(GET /api/orgs/[^/]+/retained-backups|POST /api/orgs/[^/]+/retained-backups/[^/]+/restore)$`)

func TestNoToolMayReachAHeldBackupsDownloadOrAnyOtherBackupRoute(t *testing.T) {
	for _, call := range []string{
		"POST /api/orgs/o/retained-backups/hb-1/download-link", "GET /api/orgs/o/retained-backups/hb-1", "DELETE /api/orgs/o/retained-backups/hb-1",
		"POST /api/provision/p/backup/restore", "POST /api/provision/p/backup/restore/in-place",
	} {
		if matchesAny(allowedRoutes, call) {
			t.Errorf("%s is an allowed MCP route", call)
		}
	}
}

func TestNoToolMayReachAnOrganizationsMembersOrAttachments(t *testing.T) {
	for _, call := range []string{
		"GET /api/orgs/o/iam/members/u/policies/", "POST /api/orgs/o/iam/members/u/policies/",
		"DELETE /api/orgs/o/iam/members/u/policies/ViewerAccess?scope=*", "POST /api/orgs/o/members/", "PATCH /api/orgs/o/",
		"GET /api/orgs/o/iam/policies/p/holders",
	} {
		if matchesAny(allowedRoutes, call) {
			t.Errorf("%s is an allowed MCP route", call)
		}
	}
}

// neverReached is the surface ADR 0037 keeps out of MCP: project lifecycle,
// members and roles, tiers, sign-in providers, backups and restores,
// credentials and token minting.
var neverReached = []*regexp.Regexp{
	regexp.MustCompile(`^(POST|DELETE) /api/provision/([^/]+/?)?$`),
	regexp.MustCompile(`/database$`),
	// A project container is made and removed in Studio; only a database is added to one here (EXC-943).
	regexp.MustCompile(`^(POST|DELETE) /api/projects/?([^/]+/?)?(\?.*)?$`),
	regexp.MustCompile(`/credentials`),
	regexp.MustCompile(`/members`),
	regexp.MustCompile(`/invites`),
	regexp.MustCompile(`/end-users`),
	regexp.MustCompile(`/tier`),
	regexp.MustCompile(`/sso-providers`),
	regexp.MustCompile(`/backup`),
	regexp.MustCompile(`/snapshot`),
	regexp.MustCompile(`/restore`),
	regexp.MustCompile(`/purge`),
	regexp.MustCompile(`/deletion`),
	regexp.MustCompile(`/pause|/resume`),
	regexp.MustCompile(`/api/auth/`),
	regexp.MustCompile(`/api/vault`),
	regexp.MustCompile(`/api/admin`),
	regexp.MustCompile(`/api/orgs`),
	regexp.MustCompile(`/documentdb/users`),
	regexp.MustCompile(`/previews/access`),
	regexp.MustCompile(`/previews/variables`),
	regexp.MustCompile(`/previews/database`),
	regexp.MustCompile(`^(PUT|POST|PATCH|DELETE) .*/registry-credentials`),
	// Sign-in providers carry client secrets and hooks call out to a URL: reads only (EXC-684).
	regexp.MustCompile(`^(PUT|POST|PATCH|DELETE) .*/auth-providers`),
	regexp.MustCompile(`^(PUT|POST|PATCH|DELETE) .*/auth-settings`),
	regexp.MustCompile(`/auth-hooks`),
	// Token and key minting, and where logs and metrics go.
	regexp.MustCompile(`/tokens`),
	regexp.MustCompile(`/metrics-keys`),
	regexp.MustCompile(`/log-drains`),
	// The database port and its read address are opened by an Admin in Studio.
	regexp.MustCompile(`^(PUT|POST|PATCH|DELETE) .*/db-endpoint/?(\?.*)?$`),
	regexp.MustCompile(`^(PUT|POST|PATCH|DELETE) .*/db-read-address`),
	// Storage: S3 keys are minted in Studio; objects are neither read, written nor deleted here, and a bucket is not dropped.
	regexp.MustCompile(`^POST .*/storage/s3-keys`),
	regexp.MustCompile(`/storage/(tus|v1)`),
	regexp.MustCompile(`/(upload-url|confirm-upload|download-url)`),
	regexp.MustCompile(`/objects/.`),
	regexp.MustCompile(`^(PUT|POST|PATCH|DELETE) .*/objects`),
	regexp.MustCompile(`^DELETE .*/storage/buckets`),
	regexp.MustCompile(`^(PUT|PATCH) .*/storage/buckets/[^/]+/?$`),
	regexp.MustCompile(`/storage(\?.*)?$`),
	// An app's secret is set by name and never read: every other secret route stays out.
	regexp.MustCompile(`^(GET|POST|PATCH|DELETE) .*/apps/[^/]+/secrets`),
	regexp.MustCompile(`^PUT .*/apps/[^/]+/secrets/?(\?.*)?$`),
	// One-way database changes.
	// A template's deploy answers with credentials it generated, readable once: they stay out of a conversation.
	regexp.MustCompile(`/app-templates/[^/]+/deploy`),
	regexp.MustCompile(`/upgrade`),
	regexp.MustCompile(`/major-upgrade`),
	regexp.MustCompile(`/parameters`),
}

// The patterns above catch what a tool author might reach for (EXC-684 review).
func TestNeverReachedCatchesTheSurfaceItNames(t *testing.T) {
	for _, call := range []string{
		"PUT /api/projects/p/auth-providers/github",
		"DELETE /api/projects/p/auth-providers/github",
		"PUT /api/projects/p/auth-settings/",
		"PUT /api/projects/p/auth-settings/mfa",
		"GET /api/projects/p/auth-hooks/",
		"POST /api/projects/p/sites/s/tokens",
		"GET /api/projects/p/metrics-keys/",
		"POST /api/projects/p/log-drains/",
		"PUT /api/projects/p/db-endpoint/",
		"PUT /api/projects/p/db-read-address/",
		"POST /api/projects/p/storage/s3-keys",
		"DELETE /api/projects/p/storage/buckets/b",
		"PUT /api/projects/p/storage/buckets/b",
		"PATCH /api/projects/p/storage/buckets/b",
		"POST /api/projects/p/storage/buckets/b/upload-url",
		"GET /api/projects/p/storage/buckets/b/objects/a.png",
		"DELETE /api/projects/p/storage/buckets/b/objects/a.png",
		"GET /api/projects/p/storage/buckets/b/download-url/a.png",
		"POST /api/projects/p/storage/tus",
		"GET /api/projects/p/apps/a/secrets/NAME",
		"DELETE /api/projects/p/apps/a/secrets/NAME",
		"PUT /api/projects/p/apps/a/secrets",
		"POST /api/projects/p/app-templates/valkey/deploy",
		"POST /api/provision/p/major-upgrade",
		"PUT /api/provision/p/parameters",
		"POST /api/provision/p/upgrade",
		"GET /api/projects/p/credentials",
		"POST /api/projects",
		"DELETE /api/projects/prj-abcdefghijkl",
	} {
		if !matchesAny(neverReached, call) {
			t.Errorf("%s is not on the never-list", call)
		}
	}
	for _, call := range []string{
		"GET /api/projects/p/auth-providers/",
		"GET /api/projects/p/auth-settings/",
		"GET /api/projects/p/db-endpoint/",
		"GET /api/projects/p/db-read-address/",
		"PUT /api/projects/p/db-endpoint/allowed-sources/",
		"POST /api/projects/p/db-endpoint/bans/",
		"DELETE /api/projects/p/db-endpoint/bans/?cidr=203.0.113.7",
		"PUT /api/projects/p/apps/a/secrets/NAME",
		"GET /api/projects/p/storage/buckets",
		"POST /api/projects/p/storage/buckets",
		"GET /api/projects/p/storage/buckets/b/objects?limit=5",
		"PUT /api/projects/p/storage/buckets/b/access",
		"GET /api/projects/p/functions/secrets",
		"DELETE /api/projects/p/functions/secrets/K",
		"GET /api/projects/p/storage/s3-keys",
		"DELETE /api/projects/p/storage/s3-keys/k",
		"GET /api/projects",
		"GET /api/projects/prj-abcdefghijkl/services",
		"POST /api/projects/prj-abcdefghijkl/databases",
	} {
		if matchesAny(neverReached, call) {
			t.Errorf("%s is a legitimate call but is on the never-list", call)
		}
	}
}

// Every tool in the catalogue with every feature on is either offered with
// them off or declared dark, and none names a capability MCP must never offer.
func TestEveryCatalogueEntryIsPinned(t *testing.T) {
	forbidden := regexp.MustCompile(`project_(create|delete)|create_project|delete_project|member|role_grant|tier|sso|sign_in|backup|restore|purge|credential|rotate|token|pause|resume`)
	listed := map[string]bool{}
	for _, name := range offeredTools {
		listed[name] = true
	}
	for _, entry := range catalogue() {
		if forbidden.MatchString(entry.name) && !heldBackupToolNames[entry.name] {
			t.Errorf("%s names a capability MCP must never offer", entry.name)
		}
		if entry.feature == "" {
			if !listed[entry.name] {
				t.Errorf("%s is not dark and not in offeredTools", entry.name)
			}
			continue
		}
		if darkTools[entry.name] != entry.feature {
			t.Errorf("%s is dark behind %q but darkTools says %q", entry.name, entry.feature, darkTools[entry.name])
		}
	}
	dark := map[string]bool{}
	for _, entry := range catalogue() {
		if entry.feature != "" {
			dark[entry.name] = true
		}
	}
	for name := range darkTools {
		if !dark[name] {
			t.Errorf("darkTools lists %s, which the catalogue does not make dark", name)
		}
	}
}

func TestToolCatalogueIsExactlyTheCodingSurface(t *testing.T) {
	cs := session(t, newFakeRoutes(), &recordingAudit{}, writeCaller())
	listed, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("list tools: %v", err)
	}
	got := make([]string, 0, len(listed.Tools))
	for _, tool := range listed.Tools {
		got = append(got, tool.Name)
	}
	sort.Strings(got)
	want := slices.Sorted(slices.Values(offeredTools))
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("tools:\n%v\nwant:\n%v", got, want)
	}
	forbidden := regexp.MustCompile(`project_(create|delete)|create_project|delete_project|member|role_grant|tier|sso|sign_in|backup|restore|purge|credential|rotate|token|pause|resume`)
	for _, name := range got {
		if forbidden.MatchString(name) && !heldBackupToolNames[name] {
			t.Errorf("%s names a capability MCP must never offer", name)
		}
	}
}

func TestEveryOfferedToolHasARouteCase(t *testing.T) {
	covered := map[string]bool{}
	for _, tc := range routeCases() {
		covered[tc.tool] = true
	}
	for _, name := range offeredTools {
		if !covered[name] {
			t.Errorf("%s has no routing case", name)
		}
	}
	for name := range darkTools {
		if !covered[name] {
			t.Errorf("%s has no routing case", name)
		}
	}
}

func TestNoToolLeavesItsAllowedRoutes(t *testing.T) {
	for _, tc := range routeCases() {
		for _, call := range tc.expect {
			for _, never := range neverReached {
				if never.MatchString(call) && !orgIAMRoute.MatchString(call) && !heldBackupRoute.MatchString(call) {
					t.Errorf("%s calls %s, which MCP must never reach", tc.tool, call)
				}
			}
			if !matchesAny(allowedRoutes, call) {
				t.Errorf("%s calls %s, which is not an allowed route", tc.tool, call)
			}
		}
	}
}

func matchesAny(patterns []*regexp.Regexp, value string) bool {
	for _, pattern := range patterns {
		if pattern.MatchString(value) {
			return true
		}
	}
	return false
}

// No tool may reach the credentials routes: a database password is shown to a
// person once, at creation or a reset, and never to a coding tool (EXC-759).
func TestNoAllowedRouteReachesDatabaseCredentials(t *testing.T) {
	for _, path := range []string{"/api/provision/p/credentials", "/api/provision/p/credentials/rotate", "/api/vault/secrets/projects/p/credentials/admin"} {
		for _, method := range []string{"GET", "POST", "PUT"} {
			for _, allowed := range allowedRoutes {
				if allowed.MatchString(method + " " + path) {
					t.Errorf("%s %s is allowed by %s", method, path, allowed)
				}
			}
		}
	}
}

// EXC-17: rotating the token-signing key signs every customer's access token out of its key, so no tool may reach
// it, whatever else is added to the allowed routes.
func TestNoToolMayCallTheSigningKeyRoutes(t *testing.T) {
	for _, call := range []string{
		"GET /api/admin/signing-key/status", "POST /api/admin/signing-key/stage", "POST /api/admin/signing-key/promote",
		"POST /api/admin/signing-key/retire", "POST /api/admin/signing-key/emergency", "POST /api/admin/signing-key/mirror-legacy",
	} {
		for _, allowed := range allowedRoutes {
			if allowed.MatchString(call) {
				t.Errorf("%s is an allowed MCP route (%s)", call, allowed)
			}
		}
	}
}
