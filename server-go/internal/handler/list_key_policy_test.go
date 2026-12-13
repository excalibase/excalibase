package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/iam/enforce"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// EXC-981: a key with a policy of its own lists only what that policy and its owner's both allow, in its own org.
const (
	keyListPolicy    = "pol-key-list"
	keyListOtherOrg  = "org-2"
	keyListMine      = "prj-aaaaaaaaaaaa"
	keyListHidden    = "prj-bbbbbbbbbbbb"
	keyListElsewhere = "prj-cccccccccccc"
	keyListMineDB    = "db-key-mine"
	keyListHiddenDB  = "db-key-hidden"
	keyListOtherDB   = "db-key-elsewhere"
	keyListDocument  = `{"version":1,"statements":[{"effect":"allow","actions":["project:Get","database:Get","monitoring:GetAlerts"],"resources":["project/` +
		keyListMine + `","project/` + keyListMine + `/*"]}]}`
)

// keyListGrants is the owner of both orgs, with a key policy in the first that reaches one project.
type keyListGrants struct{ listGrants }

func (*keyListGrants) KeyPolicy(_ context.Context, orgID, policyID string) (iam.Attachment, error) {
	if orgID != listOrgID || policyID != keyListPolicy {
		return iam.Attachment{}, storage.ErrPolicyNotFound
	}
	return iam.Attachment{CustomID: policyID, Version: 1, Scope: iam.ScopeAll}, nil
}

func (g *keyListGrants) PolicyDocument(ctx context.Context, orgID, policyID string, version int) ([]byte, error) {
	if policyID == keyListPolicy {
		return []byte(keyListDocument), nil
	}
	return g.listGrants.PolicyDocument(ctx, orgID, policyID, version)
}

func ownerOfBoth() *keyListGrants {
	return &keyListGrants{listGrants{byUser: map[string][]iam.Attachment{policyOnly: {{Managed: "OwnerAccess", Scope: iam.ScopeAll}}}}}
}

func attachedToBoth(orgs *fakestore.Orgs) *fakestore.Orgs {
	for _, org := range []string{listOrgID, keyListOtherOrg} {
		orgs.AddOrg(org, domain.Free)
		orgs.Attach(org, policyOnly)
	}
	return orgs
}

var keyListHomes = fixedHomes{
	keyListMineDB:   {ContainerID: keyListMine, OrgID: listOrgID},
	keyListHiddenDB: {ContainerID: keyListHidden, OrgID: listOrgID},
	keyListOtherDB:  {ContainerID: keyListElsewhere, OrgID: keyListOtherOrg},
}

// throughTheGateWithKey sends the request through the enforcing gate with the person's key of the policy above.
func throughTheGateWithKey(t *testing.T, directory listDirectory, path string, serve http.HandlerFunc) *httptest.ResponseRecorder {
	t.Helper()
	gate := enforce.New(enforce.Options{Flags: features.NewStatic(features.IAMEnforce), Grants: ownerOfBoth(), Directory: directory})
	req := httptest.NewRequest(http.MethodGet, path, nil)
	ctx := auth.SetUser(req.Context(), &domain.User{ID: policyOnly, Role: "user", Active: true})
	ctx = auth.SetToken(ctx, &domain.AccessToken{UserID: policyOnly, KeyID: "EXCKLIST", TokenHash: "EXCKLIST", PolicyRef: keyListPolicy, PolicyOrgID: listOrgID})
	w := httptest.NewRecorder()
	gate.Middleware(serve).ServeHTTP(w, req.WithContext(ctx))
	return w
}

func wantOnly(t *testing.T, route string, got []string, want string) {
	t.Helper()
	if len(got) != 1 || got[0] != want {
		t.Fatalf("%s with a key of one project: %v, want only %s", route, got, want)
	}
}

func TestAKeyListsOnlyTheProjectsOfItsPolicy(t *testing.T) {
	f := newContainerFixture(t, domain.OrgRoleOwner, 0)
	attachedToBoth(f.orgs)
	for id, org := range map[string]string{keyListMine: listOrgID, keyListHidden: listOrgID, keyListElsewhere: keyListOtherOrg} {
		project := &domain.Project{ID: id, OrgID: org, Name: id}
		if err := f.projects.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error { return w.CreateProject(context.Background(), project) }); err != nil {
			t.Fatal(err)
		}
	}
	w := throughTheGateWithKey(t, listDirectory{f.projects, f.orgs}, "/api/projects", f.handler.List)
	wantOnly(t, "GET /api/projects", listedIDs(t, w), keyListMine)
}

func TestAKeyListsOnlyTheDatabasesOfItsPolicy(t *testing.T) {
	store := &inMemoryInstanceStore{insts: map[string]*domain.DatabaseInstance{}}
	for key, home := range keyListHomes {
		store.insts[key] = &domain.DatabaseInstance{ProjectID: key, OrgID: home.OrgID, Status: "ACTIVE"}
	}
	orgs := attachedToBoth(fakestore.NewOrgs())
	h := NewProvisioningHandler(service.NewProvisioningService(store, nil, nil), orgs)
	h.SetDatabaseHomes(keyListHomes)
	w := throughTheGateWithKey(t, listDirectory{fakestore.NewProjects(), orgs}, "/api/provision/", h.ListInstances)
	wantOnly(t, "GET /api/provision/", listedIDs(t, w), keyListMineDB)
}

func TestAKeyListsOnlyTheAlertsOfItsPolicy(t *testing.T) {
	svc := service.NewAlertingService(t.TempDir())
	for key := range keyListHomes {
		svc.AddAlert(domain.Alert{ID: key, ProjectID: key, Severity: "WARNING", Message: key})
	}
	orgs := attachedToBoth(fakestore.NewOrgs())
	h := NewAlertHandler(svc)
	h.SetScope(noInstanceReads{}, orgs)
	h.SetDatabaseHomes(keyListHomes)
	for path, serve := range map[string]http.HandlerFunc{"/api/alerts/": h.GetActive, "/api/alerts/history": h.GetHistory} {
		w := throughTheGateWithKey(t, listDirectory{fakestore.NewProjects(), orgs}, path, serve)
		var alerts []domain.Alert
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &alerts) != nil {
			t.Fatalf("GET %s: %d %s", path, w.Code, w.Body)
		}
		wantOnly(t, "GET "+path, alertProjectIDs(alerts), keyListMineDB)
	}
}
