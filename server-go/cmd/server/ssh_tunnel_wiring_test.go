package main

import (
	"net/http"
	"strings"
	"testing"
)

// A leaked access token or key must not be able to open a network path to a
// database: the switch is flipped from a signed-in session only (EXC-966).
func TestSSHTunnelSwitch_OnlyASessionMayFlipIt(t *testing.T) {
	h := newRegressionHarness(t)
	const path = "/api/projects/" + matrixProjectA + "/ssh-tunnel/"
	for _, name := range []string{"orgAdminLegacyPAT", "platformAdminLegacyPAT", "scopedWritePAT", "patBoundToThisProject", "svcAuthToken", "metricsKey", "siteDeployToken"} {
		status, body := h.send(http.MethodPut, path, h.who(t, name).token, nil)
		if status != http.StatusForbidden && status != http.StatusUnauthorized {
			t.Errorf("%s: PUT answered %d %s", name, status, body)
		}
	}
	for _, name := range []string{"orgAdminLegacyPAT", "platformAdminLegacyPAT"} {
		if _, body := h.send(http.MethodPut, path, h.who(t, name).token, nil); !strings.Contains(body, "signed-in session") {
			t.Errorf("%s: the refusal does not say a session is needed: %s", name, body)
		}
	}
	// The harness store keeps no switches, so a request that reaches the handler answers 503.
	if status, body := h.send(http.MethodGet, path, h.who(t, "orgAdminLegacyPAT").token, nil); status != http.StatusServiceUnavailable {
		t.Errorf("an admin's access token does not reach the read: %d %s", status, body)
	}
	if status, body := h.send(http.MethodPut, path, h.who(t, "patBoundToOtherProject").token, nil); status != http.StatusNotFound {
		t.Errorf("a token bound to another project is told more than not found: %d %s", status, body)
	}
	if status, body := h.send(http.MethodPut, path, h.who(t, "orgAdmin").token, nil); status != http.StatusServiceUnavailable {
		t.Errorf("an admin's session does not reach the change: %d %s", status, body)
	}
}
