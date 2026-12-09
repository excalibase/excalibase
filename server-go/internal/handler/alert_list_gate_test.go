package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/iam/enforce"
	"github.com/excalibase/provisioning-poc/internal/iam/policyctx"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

const (
	gateContainer  = "prj-aaaaaaaaaaaa"
	gateFirstDB    = "proj-gate-first"
	gateSecondDB   = "proj-gate-second"
	gateAllowAll   = `{"version":1,"statements":[{"effect":"allow","actions":["*"],"resources":["*"]}]}`
	gateDenyAlerts = `{"version":1,"statements":[{"effect":"deny","actions":["monitoring:GetAlerts"],"resources":["project/prj-aaaaaaaaaaaa/database/proj-gate-second"]}]}`
)

// gateGrants is one member holding an allow-all policy and, when deny is set, a deny on one database's alerts.
type gateGrants struct{ deny bool }

func (g gateGrants) Attachments(context.Context, string, string) ([]iam.Attachment, error) {
	attachments := []iam.Attachment{{CustomID: "pol-allow", Version: 1, Scope: iam.ScopeAll}}
	if g.deny {
		attachments = append(attachments, iam.Attachment{CustomID: "pol-deny", Version: 1, Scope: iam.ScopeAll, DenyBearing: true})
	}
	return attachments, nil
}

func (gateGrants) PolicyDocument(_ context.Context, _, policyID string, _ int) ([]byte, error) {
	switch policyID {
	case "pol-allow":
		return []byte(gateAllowAll), nil
	case "pol-deny":
		return []byte(gateDenyAlerts), nil
	}
	return nil, errors.New("no such policy")
}

// realListPolicy answers lists with the real enforce.Gate and lets every single-project check through.
type realListPolicy struct {
	fixedPolicy
	gate *enforce.Gate
}

func (p *realListPolicy) ForList(ctx context.Context, userID string, orgIDs []string) (policyctx.ProjectList, error) {
	return p.gate.ForList(ctx, userID, orgIDs)
}

func gateAlertIDs(t *testing.T, deny bool) []string {
	t.Helper()
	svc := service.NewAlertingService(t.TempDir())
	svc.AddAlert(domain.Alert{ID: "first", ProjectID: gateFirstDB, Severity: "WARNING", Message: "first"})
	svc.AddAlert(domain.Alert{ID: "second", ProjectID: gateSecondDB, Severity: "WARNING", Message: "second"})
	instances := fakestore.NewInstances()
	for _, key := range []string{gateFirstDB, gateSecondDB} {
		instances.Items[key] = &domain.DatabaseInstance{ProjectID: key, OrgID: alertOrgA, Status: "ACTIVE"}
	}
	orgs := fakestore.NewOrgs()
	orgs.ByID[alertOrgA] = &domain.Org{ID: alertOrgA}
	orgs.AddMember(alertOrgA, alertMemberA, domain.OrgRoleViewer)
	h := NewAlertHandler(svc)
	h.SetScope(instances, orgs)
	h.SetDatabaseContainers(alertContainers{gateFirstDB: gateContainer, gateSecondDB: gateContainer})

	gate := enforce.New(enforce.Options{Flags: features.NewStatic(features.IAM), Grants: gateGrants{deny: deny}})
	policy := &realListPolicy{fixedPolicy: fixedPolicy{allow: func(authz.Action) bool { return true }}, gate: gate}
	user := &domain.User{ID: alertMemberA, Role: "user", Active: true}
	ctx := policyctx.With(auth.SetToken(auth.SetUser(context.Background(), user), &domain.AccessToken{}), policy)
	recorder := httptest.NewRecorder()
	h.GetActive(recorder, httptest.NewRequest(http.MethodGet, "/api/alerts/", nil).WithContext(ctx))
	var alerts []domain.Alert
	if recorder.Code != http.StatusOK || json.Unmarshal(recorder.Body.Bytes(), &alerts) != nil {
		t.Fatalf("status %d %s", recorder.Code, recorder.Body)
	}
	return alertProjectIDs(alerts)
}

// With the policies on, a grant on a database lists its alerts, and a deny on one database hides only that one.
func TestAlertListThroughTheRealGateNamesTheDatabase(t *testing.T) {
	if got := gateAlertIDs(t, false); len(got) != 2 {
		t.Errorf("grant on both databases: %v, want both alerts", got)
	}
	got := gateAlertIDs(t, true)
	if len(got) != 1 || got[0] != gateFirstDB {
		t.Errorf("deny on %s: %v, want only %s", gateSecondDB, got, gateFirstDB)
	}
}
