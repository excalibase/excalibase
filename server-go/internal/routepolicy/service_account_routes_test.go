package routepolicy

import (
	"net/http"
	"testing"
)

// The set is the plan's v1 set and nothing else: the four deploy writes, the routes with no tenant, and reads of
// one project that sit on the Viewer rung.
func TestServiceAccountRoutesAreOnlyTheV1Set(t *testing.T) {
	deploys := map[Key]bool{}
	for _, route := range serviceAccountDeploys {
		deploys[Key{Method: route.method, Pattern: route.pattern}] = true
	}
	selves := map[Key]bool{}
	for _, route := range serviceAccountSelf {
		selves[Key{Method: route.method, Pattern: route.pattern}] = true
	}
	marked := 0
	for _, row := range Table() {
		if !row.ServiceAccount {
			continue
		}
		marked++
		for _, method := range row.expandMethods() {
			key := Key{Method: method, Pattern: row.Pattern}
			switch {
			case deploys[key] && row.MinRole == "developer":
			case selves[key] && row.Param != ParamProject:
			case method == http.MethodGet && row.MinRole == "viewer" && row.Param == ParamProject:
			default:
				t.Errorf("%s is marked and is none of the v1 routes", key)
			}
		}
	}
	if marked == 0 {
		t.Fatal("no row is marked")
	}
}

// What a person's own role answers, or a secret it names, is not served to an account.
func TestServiceAccountRoutesLeaveOutWhatReadsTheCallersRole(t *testing.T) {
	for _, row := range Table() {
		if row.Pattern == projectPath+"/access/" && row.ServiceAccount {
			t.Errorf("%s answers with the caller's own role and must stay refused", row.Pattern)
		}
	}
}

func TestEveryListedServiceAccountRouteIsARow(t *testing.T) {
	index, err := Index()
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range ServiceAccountRoutes() {
		row, found := index[key]
		if !found || !row.ServiceAccount {
			t.Errorf("%s is listed and is not a marked row (%v)", key, found)
		}
	}
}
