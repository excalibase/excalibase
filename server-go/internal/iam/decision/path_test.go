package decision

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/routepolicy"
)

func rowOf(t *testing.T, method, path string) *routepolicy.Row {
	t.Helper()
	row, found := routepolicy.Lookup(method, path)
	if !found {
		t.Fatalf("%s %s is not a route", method, path)
	}
	return &row
}

func TestCheckPathAcceptsAnOrdinaryPath(t *testing.T) {
	path := "/api/projects/" + testProject + "/services"
	if verdict := CheckPath(path, "", rowOf(t, http.MethodGet, path)); verdict != PathClean {
		t.Errorf("got %s", verdict)
	}
}

func TestRawPathAndDotSegmentsAreRefused(t *testing.T) {
	object := "/api/projects/" + testProject + "/storage/buckets/photos/objects/"
	cases := []struct {
		name    string
		path    string
		rawPath string
		row     *routepolicy.Row
		want    PathVerdict
	}{
		{"an escaped slash in the project id", "/api/projects/a/b/services", "/api/projects/a%2Fb/services", nil, PathEncoded},
		{"an escaped dot pair", "/api/projects/../services", "/api/projects/%2e%2e/services", nil, PathDotSegment},
		{"an escaped dot pair the path does not show", "/api/projects/x/services", "/api/projects/%2e%2e/services", nil, PathDotSegment},
		{"a dot pair", "/api/projects/" + testProject + "/../x", "", nil, PathDotSegment},
		{"a single dot", "/api/projects/./services", "", nil, PathDotSegment},
		{"a dot pair in an object key", object + "a/../b", "", rowOf(t, http.MethodGet, object+"k"), PathDotSegment},
		{"an escaped dot pair in an object key", object + "a/../b", object + "a/%2e%2e/b", rowOf(t, http.MethodGet, object+"k"), PathDotSegment},
		{"a bad escape", "/api/projects/x", "/api/projects/%zz", nil, PathEncoded},
		{"a name that only looks like dots", "/api/projects/..a/services", "", nil, PathClean},
	}
	for _, c := range cases {
		if verdict := CheckPath(c.path, c.rawPath, c.row); verdict != c.want {
			t.Errorf("%s: got %s, want %s", c.name, verdict, c.want)
		}
	}
}

// Object keys may carry encoded bytes, and only there: the ids before the key
// stay plain, or an escape could smuggle another route's id past the matcher.
func TestEncodedBytesAreAllowedOnlyInAWildcardTail(t *testing.T) {
	object := "/api/projects/" + testProject + "/storage/buckets/photos/objects/"
	row := rowOf(t, http.MethodGet, object+"k")
	tail := object + "a b/c%2Fd"
	if verdict := CheckPath(tail, object+"a%20b/c%2Fd", row); verdict != PathClean {
		t.Errorf("encoded key: %s", verdict)
	}
	inID := "/api/projects/prj%2Daaaaaaaaaaaa/storage/buckets/photos/objects/k"
	if verdict := CheckPath("/api/projects/prj-aaaaaaaaaaaa/storage/buckets/photos/objects/k", inID, row); verdict != PathEncoded {
		t.Errorf("an escape before the tail was allowed: %s", verdict)
	}
	services := rowOf(t, http.MethodGet, "/api/projects/"+testProject+"/services")
	if verdict := CheckPath("/api/projects/"+testProject+"/services", "/api/projects/"+testProject+"/ser%76ices", services); verdict != PathEncoded {
		t.Errorf("a route with no wildcard tail allowed an escape: %s", verdict)
	}
}

// What net/url does with a request line decides what RawPath holds, so the
// rule is pinned against it rather than against hand-made values.
func TestCheckPathAgainstWhatNetURLParses(t *testing.T) {
	for target, want := range map[string]PathVerdict{
		"/api/projects/prj-aaaaaaaaaaaa/services":      PathClean,
		"/api/projects/prj-aaaaaaaaaaaa/ser%76ices":    PathEncoded,
		"/api/projects/prj-aaaaaaaaaaaa/%2e%2e/x":      PathDotSegment,
		"/api/projects/prj-aaaaaaaaaaaa%2Fx/services":  PathEncoded,
		"/api/projects/prj-aaaaaaaaaaaa/services/%2e":  PathDotSegment,
		"/api/projects/prj-aaaaaaaaaaaa/services?a=%2": PathClean,
	} {
		parsed, err := url.ParseRequestURI(target)
		if err != nil {
			t.Fatal(err)
		}
		if verdict := CheckPath(parsed.Path, parsed.RawPath, nil); verdict != want {
			t.Errorf("%s: got %s, want %s", target, verdict, want)
		}
	}
}

// A registry with a port is "host:port", and a client that escapes the segment (encodeURIComponent) sends the
// colon as %3A. That one escape is allowed in the registry segment; every other escape, and any other route, is not.
func TestARegistryColonMayBeEscaped(t *testing.T) {
	base := "/api/projects/" + testProject + "/registry-credentials/"
	row := rowOf(t, http.MethodPut, base+"registry.example.org")
	for name, c := range map[string]struct {
		path, raw string
		row       *routepolicy.Row
		want      PathVerdict
	}{
		"escaped colon":            {base + "registry.example.org:5000", base + "registry.example.org%3A5000", row, PathClean},
		"escaped colon lower case": {base + "registry.example.org:5000", base + "registry.example.org%3a5000", row, PathClean},
		"an escaped slash":         {base + "a/b", base + "a%2Fb", row, PathEncoded},
		"an escaped dot pair":      {base + "..", base + "%2e%2e", row, PathDotSegment},
		"an escaped letter":        {base + "registry", base + "regi%73try", row, PathEncoded},
		"an escaped percent":       {base + "a%b", base + "a%25b", row, PathEncoded},
		"an escape in the project": {"/api/projects/prj-aaaaaaaaaaaa/registry-credentials/h:1", "/api/projects/prj%2Daaaaaaaaaaaa/registry-credentials/h%3A1", row, PathEncoded},
	} {
		if got := CheckPath(c.path, c.raw, c.row); got != c.want {
			t.Errorf("%s: got %s, want %s", name, got, c.want)
		}
	}
	services := rowOf(t, http.MethodGet, "/api/projects/"+testProject+"/services")
	if got := CheckPath("/api/projects/"+testProject+"/services:1", "/api/projects/"+testProject+"/services%3A1", services); got != PathEncoded {
		t.Errorf("another route allowed an escaped colon: %s", got)
	}
}
