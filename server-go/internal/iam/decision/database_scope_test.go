package decision

import (
	"net/http"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/iam"
)

const (
	firstKey     = "proj-key0000001"
	firstPublic  = "db-public0001"
	secondKey    = "proj-key0000002"
	secondPublic = "db-public0002"
)

var (
	firstSpellings  = []string{firstKey, firstPublic}
	secondSpellings = []string{secondKey, secondPublic}
)

// twoDatabases is one container holding two databases.
func twoDatabases() *fakeDirectory {
	dir := newDirectory()
	dir.databases[secondKey] = testProject
	dir.aliases[secondKey], dir.aliases[secondPublic] = secondKey, secondKey
	return dir
}

// perDatabasePaths are one request of each service whose rows are stored under the database key.
func perDatabasePaths(id string) map[string]struct{ method, path, suffix string } {
	projects, provision := "/api/projects/"+id, "/api/provision/"+id
	return map[string]struct{ method, path, suffix string }{
		"bucket":           {http.MethodGet, projects + "/storage/buckets/uploads/objects", "/bucket/uploads"},
		"bucket list":      {http.MethodGet, projects + "/storage/buckets", ""},
		"function":         {http.MethodGet, projects + "/functions/fn-1/logs", "/function/fn-1"},
		"function secrets": {http.MethodGet, projects + "/functions/secrets", ""},
		"app":              {http.MethodGet, projects + "/apps/app-1/deploys", "/app/app-1"},
		"site":             {http.MethodGet, projects + "/sites/site-1/deploys", "/site/site-1"},
		"end users":        {http.MethodGet, projects + "/end-users/", ""},
		"auth settings":    {http.MethodGet, projects + "/auth-settings/", ""},
		"cors":             {http.MethodGet, projects + "/cors/", ""},
		"ai activity":      {http.MethodGet, projects + "/ai-activity/", ""},
		"ai token revoke":  {http.MethodDelete, projects + "/ai-activity/tokens/abc123", ""},
		"schema":           {http.MethodGet, "/api/schema/" + id + "/tables", ""},
		"backup":           {http.MethodGet, provision + "/backup/list", ""},
		"monitoring":       {http.MethodGet, provision + "/metrics/current", ""},
		"documentdb":       {http.MethodGet, provision + "/documentdb/users/", ""},
		"database":         {http.MethodGet, provision + "/credentials", ""},
		"deletion cancel":  {http.MethodPost, provision + "/deletion/cancel", ""},
	}
}

func TestEveryPerDatabaseServiceIsNamedUnderItsDatabase(t *testing.T) {
	for _, id := range append(firstSpellings, secondSpellings...) {
		key := map[bool]string{true: firstKey, false: secondKey}[id == firstKey || id == firstPublic]
		for name, request := range perDatabasePaths(id) {
			resource := resolveOf(t, twoDatabases(), request.method, request.path)
			want := "project/" + testProject + "/database/" + key + request.suffix
			if resource.Kind != KindProject || resource.Name != want {
				t.Errorf("%s via %s resolved to %+v, want %q", name, id, resource, want)
			}
		}
	}
}

func TestAPerDatabaseServiceReachedByTheContainerIdIsUnresolved(t *testing.T) {
	for name, request := range perDatabasePaths(testProject) {
		if strings.Contains(request.path, "/ai-activity/") {
			continue
		}
		resource := resolveOf(t, twoDatabases(), request.method, request.path)
		if resource.Kind != KindUnresolved || resource.Unavailable {
			t.Errorf("%s via the container id resolved to %+v", name, resource)
		}
	}
}

func TestTheContainersOwnAiActivityIsNamedByTheContainer(t *testing.T) {
	onlyFirstDatabase := &fakeSource{
		byOrg: map[string][]iam.Attachment{testOrg: {{CustomID: "pol-ai", Version: 1, Scope: iam.ScopeAll}}},
		docs: map[string]string{"pol-ai": `{"version":1,"statements":[{"effect":"allow","actions":["project:ListAiActivity","project:RevokeAiToken"],"resources":["project/` +
			testProject + `/database/` + firstKey + `"]}]}`},
	}
	for _, name := range []string{"ai activity", "ai token revoke"} {
		request := perDatabasePaths(testProject)[name]
		if resource := resolveOf(t, twoDatabases(), request.method, request.path); resource.Name != "project/"+testProject {
			t.Errorf("%s by the container id resolved to %+v", name, resource)
		}
		if got := evaluate(t, twoDatabases(), onlyFirstDatabase, userCaller, request.method, request.path); got.Allowed {
			t.Errorf("an allow on one database reached the container's %s: %+v", name, got)
		}
	}
}

func TestAddingADatabaseNamesTheContainerAndRefusesADatabaseId(t *testing.T) {
	own := resolveOf(t, twoDatabases(), http.MethodPost, "/api/projects/"+testProject+"/databases")
	if own.Kind != KindProject || own.Name != "project/"+testProject {
		t.Errorf("by the container id: %+v", own)
	}
	for _, id := range firstSpellings {
		if got := resolveOf(t, twoDatabases(), http.MethodPost, "/api/projects/"+id+"/databases"); got.Kind != KindUnresolved {
			t.Errorf("by database id %s: %+v", id, got)
		}
	}
}

func TestContainerLevelRowsStillNameTheContainerThroughADatabaseId(t *testing.T) {
	for _, path := range []string{"/api/projects/" + firstKey + "/services", "/api/projects/" + firstPublic + "/access/"} {
		resource := resolveOf(t, twoDatabases(), http.MethodGet, path)
		if resource.Name != "project/"+testProject {
			t.Errorf("%s resolved to %+v", path, resource)
		}
	}
}

func policySource(document string) *fakeSource {
	return &fakeSource{
		byOrg: map[string][]iam.Attachment{testOrg: {
			{Managed: "OwnerAccess", Scope: iam.ScopeAll},
			{CustomID: "pol-custom", Version: 1, Scope: iam.ScopeAll, DenyBearing: true},
		}},
		docs: map[string]string{"pol-custom": document},
	}
}

func TestADenyOnOneDatabaseHoldsForItsStorageFunctionsAndAuthUnderEachSpelling(t *testing.T) {
	source := policySource(`{"version":1,"statements":[{"effect":"deny","actions":["*"],"resources":["project/` + testProject + `/database/` + firstKey + `","project/` + testProject + `/database/` + firstKey + `/*"]}]}`)
	for _, spelling := range firstSpellings {
		for name, request := range perDatabasePaths(spelling) {
			got := evaluate(t, twoDatabases(), source, userCaller, request.method, request.path)
			if got.Allowed || got.Reason != ReasonExplicitDeny {
				t.Errorf("%s via %s: %+v", name, spelling, got)
			}
		}
	}
	for _, spelling := range secondSpellings {
		for name, request := range perDatabasePaths(spelling) {
			if got := evaluate(t, twoDatabases(), source, userCaller, request.method, request.path); !got.Allowed {
				t.Errorf("the other database's %s via %s was refused: %+v", name, spelling, got)
			}
		}
	}
}

func TestAnAllowOnOneDatabaseReachesItsAiActivityUnderEachSpellingAndNotTheOthers(t *testing.T) {
	source := &fakeSource{
		byOrg: map[string][]iam.Attachment{testOrg: {{CustomID: "pol-ai", Version: 1, Scope: iam.ScopeAll}}},
		docs: map[string]string{"pol-ai": `{"version":1,"statements":[{"effect":"allow","actions":["project:ListAiActivity","project:RevokeAiToken"],"resources":["project/` +
			testProject + `/database/` + firstKey + `"]}]}`},
	}
	for _, name := range []string{"ai activity", "ai token revoke"} {
		for _, spelling := range firstSpellings {
			request := perDatabasePaths(spelling)[name]
			if got := evaluate(t, twoDatabases(), source, userCaller, request.method, request.path); !got.Allowed {
				t.Errorf("%s via %s was refused: %+v", name, spelling, got)
			}
		}
		for _, spelling := range secondSpellings {
			request := perDatabasePaths(spelling)[name]
			if got := evaluate(t, twoDatabases(), source, userCaller, request.method, request.path); got.Allowed {
				t.Errorf("the other database's %s via %s was allowed: %+v", name, spelling, got)
			}
		}
	}
}

func TestAnAllowOnABucketOfOneDatabaseDoesNotReachTheSameNameInAnother(t *testing.T) {
	source := &fakeSource{
		byOrg: map[string][]iam.Attachment{testOrg: {{CustomID: "pol-uploads", Version: 1, Scope: iam.ScopeAll}}},
		docs: map[string]string{"pol-uploads": `{"version":1,"statements":[{"effect":"allow","actions":["storage:ReadObjects"],"resources":["project/` +
			testProject + `/database/` + firstKey + `/bucket/uploads"]}]}`},
	}
	for _, spelling := range firstSpellings {
		path := "/api/projects/" + spelling + "/storage/buckets/uploads/objects"
		if got := evaluate(t, twoDatabases(), source, userCaller, http.MethodGet, path); !got.Allowed {
			t.Errorf("its own bucket via %s: %+v", spelling, got)
		}
	}
	for _, spelling := range secondSpellings {
		path := "/api/projects/" + spelling + "/storage/buckets/uploads/objects"
		if got := evaluate(t, twoDatabases(), source, userCaller, http.MethodGet, path); got.Allowed || got.Reason != ReasonNoAllow {
			t.Errorf("the other database's bucket via %s: %+v", spelling, got)
		}
	}
}

func TestADatabaseActionOnTheContainerIdIsADeny(t *testing.T) {
	source := &fakeSource{byOrg: memberOf(testOrg, "OwnerAccess")}
	got := evaluate(t, twoDatabases(), source, userCaller, http.MethodGet, "/api/provision/"+testProject+"/credentials")
	if got.Allowed || got.Reason != ReasonUnresolved {
		t.Errorf("got %+v", got)
	}
}
