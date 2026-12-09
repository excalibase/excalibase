package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/iam"
)

// denyFor attaches one deny, to everyone in org A, on the resources given.
func denyFor(t *testing.T, source *enforceSource, name string, action authz.Action, resource string) {
	t.Helper()
	source.extra = func(orgID, _ string) []iam.Attachment {
		if orgID != matrixOrgA {
			return nil
		}
		return []iam.Attachment{{CustomID: name, Version: 1, DenyBearing: true, Scope: iam.ScopeAll}}
	}
	source.documents = map[string][]byte{name: denyDocument(t, action, resource)}
}

func (h *policyHarness) post(path, token, body string) (int, string) {
	h.reseed()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	recorder := httptest.NewRecorder()
	h.router.ServeHTTP(recorder, req)
	return recorder.Code, recorder.Body.String()
}

type rights struct {
	Role          string `json:"role"`
	CanDelete     bool   `json:"canDelete"`
	CanAdminister bool   `json:"canAdminister"`
}

func rightsOf(t *testing.T, harness *policyHarness, token string) rights {
	t.Helper()
	code, body := harness.request(http.MethodGet, "/api/projects/"+matrixProjectA+"/access/", token)
	var got rights
	if err := json.Unmarshal([]byte(body), &got); err != nil || code != http.StatusOK {
		t.Fatalf("the rights endpoint answered %d %q", code, body)
	}
	return got
}

// The rights a caller is told they hold follow the policies too: a deny on one admin-rung action of the project
// takes the Admin rung off, leaves the Developer rung, and changes nothing while the flag is off.
func TestIAMEnforcement_TheRightsAnAdminIsToldFollowThePolicies(t *testing.T) {
	silenceRecovererStacks(t)
	for name, tc := range map[string]struct {
		flags            func() bool
		denied           bool
		canDelete, admin bool
	}{
		"flag on, no deny":  {func() bool { return true }, false, true, true},
		"flag on, a deny":   {func() bool { return true }, true, true, false},
		"flag off, a deny":  {func() bool { return false }, true, true, true},
		"flag off, no deny": {func() bool { return false }, false, true, true},
	} {
		t.Run(name, func(t *testing.T) {
			source := newEnforceSource()
			if tc.denied {
				denyFor(t, source, "no-credentials", authz.DatabaseGetCredentials, "project/"+matrixContainerA+"/*")
			}
			flags := iamOff()
			if tc.flags() {
				flags = iamOn()
			}
			harness, principals, _ := enforcedMatrix(t, source, flags)
			got := rightsOf(t, harness, principalNamed(t, principals, "orgAdmin").token)
			if got.CanDelete != tc.canDelete || got.CanAdminister != tc.admin {
				t.Errorf("canDelete=%v canAdminister=%v, want %v and %v", got.CanDelete, got.CanAdminister, tc.canDelete, tc.admin)
			}
		})
	}
}

// Creating a project names its org in the body, so the gate cannot decide it before the handler; the handler's own
// check follows the policies: a deny on project:Create in the org refuses an Admin the role lets create.
func TestIAMEnforcement_AProjectCreatedByNameFollowsThePolicies(t *testing.T) {
	silenceRecovererStacks(t)
	body := `{"orgId":"` + matrixOrgA + `","name":"shop"}`
	for name, tc := range map[string]struct {
		on, denied bool
		refused    bool
	}{
		"flag on, no deny": {true, false, false},
		"flag on, a deny":  {true, true, true},
		"flag off, a deny": {false, true, false},
	} {
		t.Run(name, func(t *testing.T) {
			source := newEnforceSource()
			if tc.denied {
				denyFor(t, source, "no-create", authz.ProjectCreate, "org")
			}
			flags := iamOff()
			if tc.on {
				flags = iamOn()
			}
			harness, principals, _ := enforcedMatrix(t, source, flags)
			code, answer := harness.post("/api/projects", principalNamed(t, principals, "orgAdmin").token, body)
			if tc.refused && code != http.StatusForbidden || !tc.refused && code == http.StatusForbidden {
				t.Errorf("%d %q, refused want %v", code, answer, tc.refused)
			}
		})
	}
}
