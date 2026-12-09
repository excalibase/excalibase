package routepolicy

import (
	"strings"
	"testing"
)

func TestLookupResolvesARequestToItsRow(t *testing.T) {
	row, ok := Lookup("POST", "/api/provision/proj-abc/pause")
	if !ok || row.Pattern != "/api/provision/{projectId}/pause" || !row.MySQL {
		t.Errorf("pause: %+v %v", row, ok)
	}
	row, ok = Lookup("GET", "/api/provision/proj-abc/backup/wal-lag")
	if !ok || row.MySQL || !row.Database {
		t.Errorf("wal-lag: %+v %v", row, ok)
	}
	if _, ok := Lookup("GET", "/api/nowhere"); ok {
		t.Error("an unknown route resolved")
	}
}

// chi reports "/db-endpoint/" as "/db-endpoint"; every row, trailing slash
// or not, must still be found by a request to its own path.
func TestLookupFindsEveryRowByItsOwnPath(t *testing.T) {
	index, err := Index()
	if err != nil {
		t.Fatal(err)
	}
	for key := range index {
		path := strings.NewReplacer("{", "", "}", "", "*", "x").Replace(key.Pattern)
		row, ok := Lookup(key.Method, path)
		if !ok || row.Pattern != key.Pattern {
			t.Errorf("%s %s found %v (%q)", key.Method, path, ok, row.Pattern)
		}
	}
}

// Studio asks for ".../db-endpoint" while the row is ".../db-endpoint/"; the
// router serves both, so the table must answer both (EXC-592).
func TestLookupFindsASlashRowWithoutItsSlash(t *testing.T) {
	row, ok := Lookup("GET", "/api/projects/proj-1/db-endpoint")
	if !ok || !row.MySQL {
		t.Fatalf("found %v, row %+v", ok, row)
	}
}

func TestLookupMatchReportsThePathParameters(t *testing.T) {
	match, ok := LookupMatch("GET", "/api/projects/prj-abc/apps/app-1/deploys/d-9")
	if !ok || match.Row.Pattern != "/api/projects/{projectId}/apps/{appId}/deploys/{deployId}" {
		t.Fatalf("found %v: %q", ok, match.Row.Pattern)
	}
	want := map[string]string{"projectId": "prj-abc", "appId": "app-1", "deployId": "d-9"}
	for name, value := range want {
		if match.Params[name] != value {
			t.Errorf("param %s = %q, want %q", name, match.Params[name], value)
		}
	}
	if len(match.Params) != len(want) {
		t.Errorf("extra params: %v", match.Params)
	}
}

func TestLookupMatchOfAnUnknownRouteHasNoParams(t *testing.T) {
	match, ok := LookupMatch("GET", "/api/nowhere/x")
	if ok || match.Params != nil || match.Row.Pattern != "" {
		t.Errorf("an unknown route matched: %+v", match)
	}
}

func TestLookupMatchParamsAreNotSharedBetweenCalls(t *testing.T) {
	first, _ := LookupMatch("GET", "/api/projects/prj-a/apps/app-1/deploys/d-1")
	first.Params["projectId"] = "prj-tampered"
	second, _ := LookupMatch("GET", "/api/projects/prj-b/apps/app-2/deploys/d-2")
	if second.Params["projectId"] != "prj-b" {
		t.Errorf("params leaked between calls: %v", second.Params)
	}
}
