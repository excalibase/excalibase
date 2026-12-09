package main

import (
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/routepolicy"
)

// slashVariant is the request path with its trailing slash toggled.
func slashVariant(path string) string {
	if strings.HasSuffix(path, "/") {
		return strings.TrimSuffix(path, "/")
	}
	return path + "/"
}

// routerServes is whether the real router has a handler for the request: an
// unmounted path answers chi's own 404 and an unmounted method its 405, and
// every mounted route answers something else to a signed-in member.
// A handler that panics on its unwired fakes was reached, so it counts as served.
func routerServes(h *policyHarness, method, path, token string) (served bool) {
	defer func() {
		if recover() != nil {
			served = true
		}
	}()
	code, body := h.request(method, path, token)
	return code != http.StatusMethodNotAllowed && !(code == http.StatusNotFound && strings.TrimSpace(body) == "404 page not found")
}

// isBareTusPath is the one request the table answers and the router does not:
// the tus mount has a wildcard row, which chi's lookup matches with an empty
// tail while the real mount does not. It is a 404 in production, so a row for
// it only means a decision is made on a request that never reaches a handler.
func isBareTusPath(path string) bool {
	return strings.HasSuffix(strings.TrimSuffix(path, "/"), "/storage/tus")
}

// silenceRecovererStacks keeps the stack the router's Recoverer prints for each
// handler that meets an unwired fake out of the test log.
func silenceRecovererStacks(t *testing.T) {
	t.Helper()
	devNull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	saved := os.Stderr
	os.Stderr = devNull
	t.Cleanup(func() {
		os.Stderr = saved
		_ = devNull.Close()
	})
}

// The decision function picks its row with routepolicy.LookupMatch. A request
// the real router serves but the table does not find is judged by no row, and
// one the table finds but the router does not serve is judged for nothing, so
// HEAD and a toggled trailing slash must never be served without a row.
func TestLookupMatchPicksTheRowTheRealRouterServes(t *testing.T) {
	harness, principals := policyRouter(t)
	silenceRecovererStacks(t)
	owner := principalNamed(t, principals, "orgOwner").token
	index, err := routepolicy.Index()
	if err != nil {
		t.Fatal(err)
	}
	compared := 0
	for key, row := range index {
		if row.Auth != routepolicy.AuthSession || row.HiddenFromOthers || row.Permission != "" || row.Param == routepolicy.ParamNone {
			continue
		}
		path := concreteRequestPath(key.Pattern)
		for _, method := range []string{key.Method, http.MethodHead} {
			for _, candidate := range []string{path, slashVariant(path)} {
				compared++
				checkLookupAgainstRouter(t, harness, method, candidate, owner)
			}
		}
	}
	if compared < 1000 {
		t.Errorf("only %d requests compared", compared)
	}
}

func checkLookupAgainstRouter(t *testing.T, harness *policyHarness, method, path, token string) {
	t.Helper()
	_, found := routepolicy.LookupMatch(method, path)
	served := routerServes(harness, method, path, token)
	switch {
	case served && !found:
		t.Errorf("%s %s: the router serves it and the table finds no row", method, path)
	case found && !served && !isBareTusPath(path):
		t.Errorf("%s %s: the table finds a row for a request the router does not serve", method, path)
	}
}
