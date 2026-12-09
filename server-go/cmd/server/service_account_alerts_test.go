package main

import (
	"net/http"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/authz"
)

// The project alert read is marked for service accounts; its handler answers from the route's own policy
// decision and never asks for a person. The platform-wide alert reads, which do need a person to scope them,
// are not marked and stay refused by the gate.
func TestServiceAccountReadsProjectAlertsWhenAPolicyAllowsIt(t *testing.T) {
	world := newAccountWorld(t)
	world.allowing(string(authz.MonitoringGetAlerts))
	code, body := world.call(http.MethodGet, "/api/alerts/project/"+matrixProjectA+"/")
	if code != http.StatusOK || strings.TrimSpace(body) != "[]" {
		t.Fatalf("an allowed account got %d %q", code, strings.TrimSpace(body))
	}
	for _, path := range []string{"/api/alerts/", "/api/alerts/history"} {
		if code, body := world.call(http.MethodGet, path); !isServiceAccountRefusal(code, body) {
			t.Errorf("%s: %d %q, want the gate's refusal of a route that needs a person", path, code, body)
		}
	}
}

func TestServiceAccountWithoutTheAlertsActionIsRefusedTheProjectAlerts(t *testing.T) {
	world := newAccountWorld(t)
	world.allowing(string(authz.ProjectGet))
	code, body := world.call(http.MethodGet, "/api/alerts/project/"+matrixProjectA+"/")
	if code != http.StatusForbidden || strings.TrimSpace(body) != bodyNotPermitted {
		t.Fatalf("%d %q", code, strings.TrimSpace(body))
	}
}
