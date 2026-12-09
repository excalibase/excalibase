package routepolicy

import "net/http"

// serviceAccountRoute names one route a service account may call: a method and the pattern chi reports.
type serviceAccountRoute struct {
	method  string
	pattern string
}

const (
	projectPath   = "/api/projects/{projectId}"
	provisionPath = "/api/provision/{projectId}"
	schemaPath    = "/api/schema/{projectId}"
	alertsPath    = "/api/alerts/project/{projectId}"
)

// routesOf names one method on each suffix of a path prefix; the suffix has no leading slash.
func routesOf(method, prefix string, suffixes ...string) []serviceAccountRoute {
	routes := make([]serviceAccountRoute, len(suffixes))
	for i, suffix := range suffixes {
		routes[i] = serviceAccountRoute{method, prefix + "/" + suffix}
	}
	return routes
}

func join(groups ...[]serviceAccountRoute) []serviceAccountRoute {
	var all []serviceAccountRoute
	for _, group := range groups {
		all = append(all, group...)
	}
	return all
}

// serviceAccountDeploys are the writes of the v1 set (EXC-444 section 2.1): a deploy of an app, a site or a
// function, and the redeploy of an app deploy.
var serviceAccountDeploys = join(
	routesOf(http.MethodPost, projectPath,
		"apps/{appId}/deploy",
		"apps/{appId}/deploys/{deployId}/redeploy",
		"sites/{siteId}/deploy",
		"functions/",
	),
)

// serviceAccountSelf are the routes that name no tenant: its own identity and the catalogs.
var serviceAccountSelf = []serviceAccountRoute{
	{http.MethodGet, "/api/auth/me"},
	{http.MethodGet, "/api/postgres/catalog"},
	{http.MethodGet, "/api/mysql/catalog"},
	{http.MethodGet, "/api/tiers/"},
	{http.MethodGet, "/api/notices/active"},
}

// serviceAccountReads are every Viewer-rung read of one project (section 2.1) that serves a plain GET, bar
// GET .../access/, which answers with the caller's own role and so stays refused until it can answer for an account.
var serviceAccountReads = join(
	routesOf(http.MethodGet, provisionPath,
		"",
		"maintenance-window",
		"replicas/",
		"replicas/{replicaId}/promotion",
		"major-upgrade/",
		"cluster",
		"metrics/current",
		"metrics/history",
		"performance/summary",
		"performance/top-queries",
		"performance/wait-events",
		"requests",
		"slow-queries/",
		"activity/",
	),
	routesOf(http.MethodGet, schemaPath,
		"advisors/performance",
		"advisors/security",
		"connection-test",
		"extensions",
		"functions",
		"policies",
		"relationships",
		"roles",
		"tables",
		"tables/{tableName}/columns",
		"tables/{tableName}/indexes",
		"tables/{tableName}/checks",
		"tables/{tableName}/rows",
		"triggers",
		"types",
	),
	routesOf(http.MethodGet, projectPath,
		"info/",
		"functions/",
		"functions/_metadata",
		"functions/runtime/status",
		"functions/{fnId}/",
		"containers/metrics",
		"metrics/",
		"realtime/tables",
		"documentdb/databases",
		"documentdb/databases/{database}/collections",
		"documentdb/databases/{database}/collections/{collection}/documents",
		"documentdb/databases/{database}/collections/{collection}/count",
		"documentdb/databases/{database}/collections/{collection}/sample",
		"documentdb/databases/{database}/collections/{collection}/indexes",
		"storage/buckets",
		"storage/buckets/{bucket}/objects",
		"storage/buckets/{bucket}/objects/*",
		"storage/buckets/{bucket}/download-url/*",
		"storage/s3-keys",
		"apps/",
		"apps/{appId}/",
		"apps/{appId}/deploys",
		"apps/{appId}/deploys/{deployId}",
		"app-network/",
		"app-templates/",
		"app-templates/{templateId}",
		"registry-credentials/",
		"apps/{appId}/certificate",
		"apps/{appId}/domains/",
		"sites/",
		"sites/{siteId}/",
		"sites/{siteId}/deploys",
		"sites/{siteId}/deploys/{deployId}",
		"sites/limits",
		"sites/{siteId}/domains",
		"sites/{siteId}/git",
		"sites/{siteId}/builds",
		"sites/{siteId}/previews",
		"apps/{appId}/git",
		"apps/{appId}/builds",
		"apps/{appId}/previews",
		"services",
	),
	routesOf(http.MethodGet, alertsPath,
		"",
	),
)

// withServiceAccountRoutes marks the rows of the v1 set. A row that is not named here refuses a service account
// before its handler runs.
func withServiceAccountRoutes(rows []Row) []Row {
	marked := serviceAccountRouteSet()
	out := make([]Row, len(rows))
	for i, row := range rows {
		out[i] = row
		out[i].ServiceAccount = row.callableBy(marked)
	}
	return out
}

// ServiceAccountRoutes lists the routes a service account may call, for the tests and the docs that pin them.
func ServiceAccountRoutes() []Key {
	var keys []Key
	for _, group := range [][]serviceAccountRoute{serviceAccountDeploys, serviceAccountSelf, serviceAccountReads} {
		for _, route := range group {
			keys = append(keys, Key{Method: route.method, Pattern: route.pattern})
		}
	}
	return keys
}

func serviceAccountRouteSet() map[Key]bool {
	set := map[Key]bool{}
	for _, key := range ServiceAccountRoutes() {
		set[key] = true
	}
	return set
}

// callableBy reports whether every method the row serves is in the set: a row that also serves a method the
// set does not name is not marked.
func (r Row) callableBy(set map[Key]bool) bool {
	methods := r.expandMethods()
	for _, method := range methods {
		if !set[Key{Method: method, Pattern: r.Pattern}] {
			return false
		}
	}
	return len(methods) > 0
}
