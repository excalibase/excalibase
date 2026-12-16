package main

import (
	"net/http"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/features"
)

const (
	canaryPromoteRoute = "/api/projects/" + matrixProjectA + "/apps/app-1/deploys/dep-1/promote"
	canaryAbortRoute   = "/api/projects/" + matrixProjectA + "/apps/app-1/deploys/dep-1/abort"
)

// EXC-919: both the promote and the abort are mounted for a Developer.
func TestCanaryRoutes_PromoteAndAbortAreMounted(t *testing.T) {
	router, who := switchBackPlatform(t, features.NewStatic())
	for _, route := range []string{canaryPromoteRoute, canaryAbortRoute} {
		if code, body := suspendedRequest(router, http.MethodPost, route, who[callerDeveloper]); code == http.StatusNotFound && body == "404 page not found\n" || code == http.StatusMethodNotAllowed {
			t.Fatalf("%s: %d %s, want it mounted", route, code, body)
		}
	}
}

func TestCanaryRoutes_AnswerOnlyADeveloperOfTheProject(t *testing.T) {
	router, who := switchBackPlatform(t, features.NewStatic())
	for _, route := range []string{canaryPromoteRoute, canaryAbortRoute} {
		for name, token := range map[string]string{
			callerAnonymous:      "",
			callerReadOnly:       who[callerReadOnly],
			callerOtherOrg:       who[callerOtherOrg],
			callerBoundElsewhere: who[callerBoundElsewhere],
		} {
			code, body := suspendedRequest(router, http.MethodPost, route, token)
			if code != http.StatusUnauthorized && code != http.StatusForbidden && code != http.StatusNotFound {
				t.Errorf("%s %s: %d %s, want a refusal", route, name, code, body)
			}
		}
	}
	if code, body := suspendedRequest(router, http.MethodPost, canaryPromoteRoute, who[callerDeveloper]); code != http.StatusPreconditionRequired {
		t.Fatalf("developer promote with no If-Match: %d %s, want 428 from the handler", code, body)
	}
}
