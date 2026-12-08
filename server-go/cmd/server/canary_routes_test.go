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

// EXC-919: the promote exists only while canary deploys are on; the abort always does, for a Developer.
func TestCanaryRoutes_PromoteIsUnmountedWhileCanaryIsOffButAbortIsNot(t *testing.T) {
	router, who := switchBackPlatform(t, features.NewStatic(features.AppBlueGreen))
	if code, body := suspendedRequest(router, http.MethodPost, canaryPromoteRoute, who[callerDeveloper]); code != http.StatusNotFound {
		t.Fatalf("promote with the flag off: %d %s, want 404", code, body)
	}
	if code, body := suspendedRequest(router, http.MethodPost, canaryAbortRoute, who[callerDeveloper]); code == http.StatusNotFound && body == "404 page not found\n" || code == http.StatusMethodNotAllowed {
		t.Fatalf("abort with the flag off: %d %s, want it mounted", code, body)
	}
}

func TestCanaryRoutes_AnswerOnlyADeveloperOfTheProject(t *testing.T) {
	router, who := switchBackPlatform(t, features.NewStatic(features.AppBlueGreen, features.AppCanary))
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
