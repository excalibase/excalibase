package decision

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

type fakeDirectory struct {
	orgs       map[string]*domain.Org
	containers map[string]*domain.Project
	databases  map[string]string // database key -> container id
	aliases    map[string]string // alias or key -> database key
	failWith   error
	lookups    int
}

func (f *fakeDirectory) FindOrgByID(_ context.Context, id string) (*domain.Org, error) {
	f.lookups++
	if f.failWith != nil {
		return nil, f.failWith
	}
	if org, found := f.orgs[id]; found {
		return org, nil
	}
	return nil, fmt.Errorf("org not found: %w", sql.ErrNoRows)
}

func (f *fakeDirectory) FindProject(_ context.Context, id string) (*domain.Project, error) {
	f.lookups++
	if f.failWith != nil {
		return nil, f.failWith
	}
	if project, found := f.containers[id]; found {
		return project, nil
	}
	return nil, storage.ErrContainerNotFound
}

func (f *fakeDirectory) ProjectForDatabase(ctx context.Context, key string) (*domain.Project, error) {
	container, found := f.databases[key]
	if !found {
		return nil, storage.ErrContainerNotFound
	}
	return f.FindProject(ctx, container)
}

func (f *fakeDirectory) DatabaseKey(_ context.Context, alias string) (string, bool, error) {
	f.lookups++
	if f.failWith != nil {
		return "", false, f.failWith
	}
	key, found := f.aliases[alias]
	return key, found, nil
}

func newDirectory() *fakeDirectory {
	return &fakeDirectory{
		orgs: map[string]*domain.Org{testOrg: {ID: testOrg}, "org-b": {ID: "org-b"}},
		containers: map[string]*domain.Project{
			testProject:        {ID: testProject, OrgID: testOrg, Status: domain.ProjectActive},
			"prj-bbbbbbbbbbbb": {ID: "prj-bbbbbbbbbbbb", OrgID: "org-b", Status: domain.ProjectActive},
			"prj-dddddddddddd": {ID: "prj-dddddddddddd", OrgID: testOrg, Status: domain.ProjectDeleted},
		},
		databases: map[string]string{"proj-key0000001": testProject, "proj-keyofdeleted": "prj-dddddddddddd"},
		aliases: map[string]string{
			"proj-key0000001": "proj-key0000001", "db-public0001": "proj-key0000001", "proj-keyofdeleted": "proj-keyofdeleted",
		},
	}
}

// matchOf finds a row the way a request does and hands back what Resolve takes.
func matchOf(t *testing.T, method, path string) routepolicy.Match {
	t.Helper()
	match, found := routepolicy.LookupMatch(method, path)
	if !found {
		t.Fatalf("%s %s is not a route", method, path)
	}
	return match
}

func resolveOf(t *testing.T, dir Directory, method, path string) Resource {
	t.Helper()
	return Resolve(context.Background(), dir, matchOf(t, method, path), "")
}

func TestResolveFindsTheOwningOrgInTheDatabase(t *testing.T) {
	resource := resolveOf(t, newDirectory(), http.MethodGet, "/api/projects/"+testProject+"/services")
	want := Resource{Kind: KindProject, OrgID: testOrg, ProjectID: testProject, PathID: testProject, Name: "project/" + testProject}
	if resource != want {
		t.Errorf("got %+v, want %+v", resource, want)
	}
}

func TestResolveGivesEachSpellingOfADatabaseTheSameProject(t *testing.T) {
	for _, id := range []string{"proj-key0000001", "db-public0001"} {
		resource := resolveOf(t, newDirectory(), http.MethodGet, "/api/provision/"+id+"/credentials")
		if resource.OrgID != testOrg || resource.ProjectID != testProject || resource.PathID != "proj-key0000001" ||
			resource.Name != "project/"+testProject+"/database/proj-key0000001" {
			t.Errorf("%s resolved to %+v", id, resource)
		}
	}
}

func TestResolveNamesTheSubResourceOnEveryRowThatNamesOne(t *testing.T) {
	cases := []struct{ path, suffix string }{
		{"/api/projects/" + firstKey + "/apps/app-1/deploys/d-1", "/app/app-1"},
		{"/api/projects/" + firstKey + "/sites/site-1/deploys", "/site/site-1"},
		{"/api/projects/" + firstKey + "/functions/fn-1/logs", "/function/fn-1"},
		{"/api/projects/" + firstKey + "/storage/buckets/photos/objects", "/bucket/photos"},
		{"/api/projects/" + firstKey + "/apps/", ""},
	}
	for _, c := range cases {
		resource := resolveOf(t, newDirectory(), http.MethodGet, c.path)
		if resource.Name != "project/"+testProject+"/database/"+firstKey+c.suffix {
			t.Errorf("%s resolved to %q", c.path, resource.Name)
		}
	}
}

func TestResolveOfAnOrgRouteIsTheOrg(t *testing.T) {
	resource := resolveOf(t, newDirectory(), http.MethodGet, "/api/orgs/"+testOrg+"/members/")
	if resource.Kind != KindOrg || resource.OrgID != testOrg || resource.Name != "org" {
		t.Errorf("got %+v", resource)
	}
}

func TestResolveOfAProjectUnderAnOrgNeedsTheProjectToBelongToThatOrg(t *testing.T) {
	own := resolveOf(t, newDirectory(), http.MethodGet, "/api/orgs/"+testOrg+"/projects/"+testProject+"/members/")
	if own.Name != "project/"+testProject || own.OrgID != testOrg {
		t.Errorf("own project: %+v", own)
	}
	foreign := resolveOf(t, newDirectory(), http.MethodGet, "/api/orgs/"+testOrg+"/projects/prj-bbbbbbbbbbbb/members/")
	if foreign.Kind != KindUnresolved || foreign.Unavailable {
		t.Errorf("another org's project under this org's path resolved: %+v", foreign)
	}
}

func TestResolveRefusesWhatDoesNotResolve(t *testing.T) {
	for name, path := range map[string]string{
		"unknown container":    "/api/projects/prj-qqqqqqqqqqqq/services",
		"deleted container":    "/api/projects/prj-dddddddddddd/services",
		"unknown database":     "/api/provision/proj-nothere/credentials",
		"unknown alias":        "/api/provision/db-nothere/credentials",
		"deleted database":     "/api/provision/proj-keyofdeleted/credentials",
		"unknown org":          "/api/orgs/org-zzz/members/",
		"percent in the id":    "/api/projects/prj%2Faaaaaaaaaaaa/services",
		"a name over 64 chars": "/api/projects/" + strings.Repeat("a", 65) + "/services",
	} {
		t.Run(name, func(t *testing.T) {
			match, found := routepolicy.LookupMatch(http.MethodGet, path)
			if !found {
				t.Skip("not a route")
			}
			resource := Resolve(context.Background(), newDirectory(), match, "")
			if resource.Kind != KindUnresolved || resource.Unavailable {
				t.Errorf("resolved to %+v", resource)
			}
		})
	}
}

func TestResolveRefusesASubResourceOutsideTheNameGrammar(t *testing.T) {
	for _, id := range []string{"a%b", "a*b", "a b", "a/b", "x/app/y", strings.Repeat("a", 65)} {
		match := matchOf(t, http.MethodGet, "/api/projects/"+firstKey+"/apps/x/deploys/d")
		match.Params["appId"] = id
		if resource := Resolve(context.Background(), newDirectory(), match, ""); resource.Kind != KindUnresolved {
			t.Errorf("app id %q resolved to %+v", id, resource)
		}
	}
}

func TestResolveSaysUnavailableWhenTheLookupCannotAnswer(t *testing.T) {
	dir := newDirectory()
	dir.failWith = errors.New("connection refused")
	for _, path := range []string{"/api/projects/" + testProject + "/services", "/api/provision/db-public0001/credentials", "/api/orgs/" + testOrg + "/members/"} {
		resource := resolveOf(t, dir, http.MethodGet, path)
		if resource.Kind != KindUnresolved || !resource.Unavailable {
			t.Errorf("%s: %+v", path, resource)
		}
	}
}

func TestResolveOfARowWithNoTenantNamesNothing(t *testing.T) {
	if resource := resolveOf(t, newDirectory(), http.MethodGet, "/api/auth/me"); resource.Kind != KindNone {
		t.Errorf("got %+v", resource)
	}
}

func TestResolveTakesABodyOrgFromTheDatabaseNotTheCaller(t *testing.T) {
	match := matchOf(t, http.MethodPost, "/api/projects")
	if resource := Resolve(context.Background(), newDirectory(), match, "org-b"); resource.Kind != KindOrg || resource.OrgID != "org-b" {
		t.Errorf("known org: %+v", resource)
	}
	for _, body := range []string{"", "org-nope", "org/b", "*"} {
		if resource := Resolve(context.Background(), newDirectory(), match, body); resource.Kind != KindUnresolved {
			t.Errorf("body org %q resolved to %+v", body, resource)
		}
	}
}

// Every row a person may call that has a project or org in its path resolves
// when its own sample path is looked up, and a row that carries one of the
// sub-resource parameters names it. A row about the container resolves by the
// container's id; any other needs a database id.
func TestEveryRowResolvesItsResource(t *testing.T) {
	index, err := routepolicy.Index()
	if err != nil {
		t.Fatal(err)
	}
	for key, row := range index {
		if row.Auth != routepolicy.AuthSession || row.Param == routepolicy.ParamNone {
			continue
		}
		resource, path := resolveSample(t, key, containerOf(key))
		if resource.Kind == KindUnresolved {
			t.Errorf("%s %s did not resolve (%+v)", key.Method, key.Pattern, resource)
			continue
		}
		if want := subResourceWanted(row, path); want != "" && !strings.HasSuffix(resource.Name, want) {
			t.Errorf("%s %s resolved to %q, want it to end in %q", key.Method, key.Pattern, resource.Name, want)
		}
	}
}

// containerRows is written by hand, from the handlers, as method and pattern:
// the only rows served for a project container's id (ContainerProjectHandler
// resolves either id to the container; the access and member rows read only
// the project's role and members). Nothing derives it from the resolver.
var containerRows = map[string]bool{
	"GET /api/projects/{projectId}/services":                         true,
	"DELETE /api/projects/{projectId}":                               true,
	"GET /api/projects/{projectId}/access/":                          true,
	"POST /api/projects/{projectId}/databases":                       true,
	"GET /api/orgs/{orgId}/projects/{projectId}/members/":            true,
	"POST /api/orgs/{orgId}/projects/{projectId}/members/":           true,
	"PATCH /api/orgs/{orgId}/projects/{projectId}/members/{userId}":  true,
	"DELETE /api/orgs/{orgId}/projects/{projectId}/members/{userId}": true,
}

// feedRows are kept under whichever id the MCP call was made with, so they
// answer for a container's id and for a database's.
var feedRows = map[string]bool{
	"GET /api/projects/{projectId}/ai-activity/":                      true,
	"DELETE /api/projects/{projectId}/ai-activity/tokens/{tokenHash}": true,
}

func containerOf(key routepolicy.Key) bool {
	return containerRows[key.Method+" "+key.Pattern]
}

func TestEveryContainerRowIsARealRoute(t *testing.T) {
	index, err := routepolicy.Index()
	if err != nil {
		t.Fatal(err)
	}
	for name := range containerRows {
		method, pattern, _ := strings.Cut(name, " ")
		if _, found := index[routepolicy.Key{Method: method, Pattern: pattern}]; !found {
			t.Errorf("%s is not a route", name)
		}
	}
}

func resolveSample(t *testing.T, key routepolicy.Key, byContainerID bool) (Resource, string) {
	t.Helper()
	sampleValues["projectId"] = firstKey
	if byContainerID {
		sampleValues["projectId"] = testProject
	}
	defer func() { sampleValues["projectId"] = testProject }()
	path := samplePath(key.Pattern)
	return Resolve(context.Background(), newDirectory(), matchOf(t, key.Method, path), ""), path
}

// A row on one database is never resolved by the container's id, so a service
// nobody classified yet fails closed.
func TestNoPerDatabaseRowResolvesByTheContainerId(t *testing.T) {
	index, err := routepolicy.Index()
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for key, row := range index {
		if row.Auth != routepolicy.AuthSession || row.Param != routepolicy.ParamProject || containerOf(key) || feedRows[key.Method+" "+key.Pattern] {
			continue
		}
		checked++
		if resource, _ := resolveSample(t, key, true); resource.Kind != KindUnresolved {
			t.Errorf("%s %s (%s) resolved by the container id: %+v", key.Method, key.Pattern, row.Action, resource)
		}
	}
	if checked < 100 {
		t.Errorf("only %d per-database rows checked", checked)
	}
}

var sampleValues = map[string]string{
	"projectId": testProject, "orgId": testOrg, "appId": "app-1", "siteId": "site-1", "fnId": "fn-1", "bucket": "photos",
}

func samplePath(pattern string) string {
	var out strings.Builder
	for _, segment := range strings.Split(pattern, "/") {
		switch {
		case strings.HasPrefix(segment, "{"):
			name := strings.Trim(segment, "{}")
			value, known := sampleValues[name]
			if !known {
				value = "x-1"
			}
			out.WriteString("/" + value)
		case segment == "*":
			out.WriteString("/k")
		case segment != "":
			out.WriteString("/" + segment)
		}
	}
	if strings.HasSuffix(pattern, "/") {
		out.WriteString("/")
	}
	return out.String()
}

func subResourceWanted(row routepolicy.Row, path string) string {
	switch row.Action.Service() {
	case "app":
		return pick(path, "/apps/", "app")
	case "site":
		return pick(path, "/sites/", "site")
	case "function":
		return pick(path, "/functions/", "function")
	case "storage":
		return pick(path, "/buckets/", "bucket")
	}
	return ""
}

func pick(path, marker, kind string) string {
	_, rest, found := strings.Cut(path, marker)
	if !found {
		return ""
	}
	id, _, _ := strings.Cut(rest, "/")
	if id == "" || id == "x-1" || strings.HasPrefix(rest, "build-secrets") || strings.HasPrefix(rest, "server-secrets") ||
		strings.HasPrefix(rest, "limits") || strings.HasPrefix(rest, "secrets") || strings.HasPrefix(rest, "egress") ||
		strings.HasPrefix(rest, "_metadata") || strings.HasPrefix(rest, "runtime") {
		return ""
	}
	return "/" + kind + "/" + id
}
