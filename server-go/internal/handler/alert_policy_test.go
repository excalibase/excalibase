package handler

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	alertReachDB  = "db-alert-reach"
	alertHiddenDB = "db-alert-hidden"
	alertContA    = "prj-aaaaaaaaaaaa"
	alertContB    = "prj-bbbbbbbbbbbb"
)

func policyAlertHandler(t *testing.T, homes DatabaseHomes) *AlertHandler {
	t.Helper()
	svc := service.NewAlertingService(t.TempDir())
	svc.AddAlert(domain.Alert{ID: "reach", ProjectID: alertReachDB, Severity: "WARNING", Message: "reach"})
	svc.AddAlert(domain.Alert{ID: "hidden", ProjectID: alertHiddenDB, Severity: "WARNING", Message: "hidden"})
	h := NewAlertHandler(svc)
	h.SetScope(noInstanceReads{}, orgsWithMembers())
	h.SetDatabaseHomes(homes)
	return h
}

func alertsOf(t *testing.T, h *AlertHandler, grants *listGrants, userID string) (int, []string) {
	t.Helper()
	w := httptest.NewRecorder()
	h.GetActive(w, onThePolicies(grants, userID, "/api/alerts/"))
	var alerts []domain.Alert
	_ = json.Unmarshal(w.Body.Bytes(), &alerts)
	return w.Code, alertProjectIDs(alerts)
}

var alertHomes = fixedHomes{
	alertReachDB:  {ContainerID: alertContA, OrgID: listOrgID},
	alertHiddenDB: {ContainerID: alertContB, OrgID: listOrgID},
}

func TestAlertsWhilePoliciesDecideAreThoseOfTheDatabasesThePoliciesReach(t *testing.T) {
	h := policyAlertHandler(t, alertHomes)
	grants := &listGrants{byUser: map[string][]iam.Attachment{policyOnly: {viewerOn(alertContA)}}}

	if code, got := alertsOf(t, h, grants, policyOnly); code != http.StatusOK || len(got) != 1 || got[0] != alertReachDB {
		t.Fatalf("a policy-only person: %d %v, want only the reachable database's alert", code, got)
	}
	if code, got := alertsOf(t, h, grants, roleOnly); code != http.StatusOK || len(got) != 0 {
		t.Fatalf("an owner row and no attachment: %d %v, want nothing", code, got)
	}
}

func TestAlertsWhilePoliciesDecideAreNotReadFromTheRoleOrPerAlert(t *testing.T) {
	h := policyAlertHandler(t, alertHomes) // the instance store fails every read: the policy path must not need it
	grants := &listGrants{byUser: map[string][]iam.Attachment{policyOnly: {{Managed: "ViewerAccess", Scope: iam.ScopeAll}}}}
	code, got := alertsOf(t, h, grants, policyOnly)
	if code != http.StatusOK || len(got) != 2 {
		t.Fatalf("%d %v, want both alerts", code, got)
	}
	if reads := grants.reads.Load(); reads > 2 {
		t.Errorf("%d policy reads for two alerts, want a constant number", reads)
	}
}

func TestAlertsRefuseWhatTheyCannotDecide(t *testing.T) {
	grants := &listGrants{byUser: map[string][]iam.Attachment{policyOnly: {{Managed: "ViewerAccess", Scope: iam.ScopeAll}}}}
	for name, tc := range map[string]struct {
		homes  DatabaseHomes
		grants error
	}{
		"policies unreadable": {alertHomes, errors.New("platform database down")},
		"homes unreadable":    {failingHomes{}, nil},
		"homes not wired":     {nil, nil},
	} {
		t.Run(name, func(t *testing.T) {
			grants.err = tc.grants
			if code, got := alertsOf(t, policyAlertHandler(t, tc.homes), grants, policyOnly); code != http.StatusServiceUnavailable || len(got) != 0 {
				t.Errorf("%d %v, want 503 and no alerts", code, got)
			}
		})
	}
}

// noInstanceReads panics on any read, so a path that must not read instances is shown not to.
type noInstanceReads struct{ storage.InstanceStore }

func TestAlertsAreHiddenForADatabaseWhoseAlertReadIsDenied(t *testing.T) {
	h := policyAlertHandler(t, alertHomes)
	grants := &listGrants{byUser: map[string][]iam.Attachment{policyOnly: {
		{Managed: "ViewerAccess", Scope: iam.ScopeAll},
		{CustomID: "pol-deny", Version: 1, Scope: iam.ScopeAll, DenyBearing: true},
	}}}
	if code, got := alertsOf(t, h, grants, policyOnly); code != http.StatusOK || len(got) != 1 || got[0] != alertHiddenDB {
		t.Fatalf("%d %v, want only the alert of the database that is not denied", code, got)
	}
}
