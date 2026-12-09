package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/iam/enforce"
	"github.com/excalibase/provisioning-poc/internal/iam/policyctx"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

const (
	listOrgID   = "org-1"
	policyOnly  = "u-policy-only"
	roleOnly    = "u-role-only"
	listOrgName = "Acme"
)

// listGrants is what the policies of each person say, as the store holds it, and how often it is read.
type listGrants struct {
	byUser map[string][]iam.Attachment
	reads  atomic.Int64
	err    error
}

func (g *listGrants) Attachments(_ context.Context, _, userID string) ([]iam.Attachment, error) {
	g.reads.Add(1)
	return g.byUser[userID], g.err
}

// denyReachAlerts denies the alert read of one database, on top of whatever else a person holds.
const denyReachAlerts = `{"version":1,"statements":[{"effect":"deny","actions":["monitoring:GetAlerts"],"resources":["project/prj-aaaaaaaaaaaa/database/db-alert-reach"]}]}`

func (*listGrants) PolicyDocument(_ context.Context, _, policyID string, _ int) ([]byte, error) {
	if policyID == "pol-deny" {
		return []byte(denyReachAlerts), nil
	}
	return nil, errors.New("no custom policy")
}

func viewerOn(containerID string) iam.Attachment {
	return iam.Attachment{Managed: "ViewerAccess", Scope: iam.ProjectScope(containerID)}
}

// onThePolicies is the request of the person with the real gate's policy answers on it, as the enforcing gate leaves it.
func onThePolicies(grants *listGrants, userID, path string) *http.Request {
	gate := enforce.New(enforce.Options{Flags: features.NewStatic(features.IAMEnforce), Grants: grants})
	req := httptest.NewRequest(http.MethodGet, path, nil)
	ctx := policyctx.MarkDecided(policyctx.With(req.Context(), gate))
	return req.WithContext(auth.SetUser(ctx, &domain.User{ID: userID, Role: "user", Active: true}))
}

func listedIDs(t *testing.T, w *httptest.ResponseRecorder) []string {
	t.Helper()
	var rows []struct {
		ID        string `json:"id"`
		ProjectID string `json:"projectId"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &rows) != nil {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	ids := []string{}
	for _, row := range rows {
		ids = append(ids, row.ID+row.ProjectID)
	}
	return ids
}

func TestListMyOrgsWhilePoliciesDecide(t *testing.T) {
	orgs := orgsWithMembers()
	grants := &listGrants{byUser: map[string][]iam.Attachment{policyOnly: {{Managed: "DeveloperAccess", Scope: iam.ScopeAll}}}}
	h := NewOrgHandler(orgs, nil)

	w := httptest.NewRecorder()
	h.ListMyOrgs(w, onThePolicies(grants, policyOnly, "/api/orgs/"))
	var got []domain.Org
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || len(got) != 1 || got[0].ID != listOrgID || got[0].Role != domain.OrgRoleDeveloper {
		t.Fatalf("a policy-only person: %d %s, want their org with the policy's role", w.Code, w.Body)
	}

	w = httptest.NewRecorder()
	h.ListMyOrgs(w, onThePolicies(grants, roleOnly, "/api/orgs/"))
	if w.Code != http.StatusOK || w.Body.String() != "[]\n" {
		t.Fatalf("an owner row and no attachment: %d %q, want an empty list", w.Code, w.Body)
	}

	grants.err = errors.New("platform database down")
	w = httptest.NewRecorder()
	h.ListMyOrgs(w, onThePolicies(grants, policyOnly, "/api/orgs/"))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("unreadable policies: %d %s, want 503", w.Code, w.Body)
	}
}

func orgsWithMembers() storage.OrgStore {
	orgs := fakestore.NewOrgs()
	orgs.AddOrg(listOrgID, domain.Free)
	orgs.Attach(listOrgID, policyOnly)
	orgs.AddMember(listOrgID, roleOnly, domain.OrgRoleOwner)
	return orgs
}

func TestListProjectsWhilePoliciesDecide(t *testing.T) {
	f := newContainerFixture(t, domain.OrgRoleOwner, 0)
	f.orgs.AddMember(listOrgID, roleOnly, domain.OrgRoleOwner)
	f.orgs.Attach(listOrgID, policyOnly)
	reachable, hidden := "prj-aaaaaaaaaaaa", "prj-bbbbbbbbbbbb"
	for _, id := range []string{reachable, hidden} {
		addContainer(t, f, id)
	}
	grants := &listGrants{byUser: map[string][]iam.Attachment{policyOnly: {viewerOn(reachable)}}}

	w := httptest.NewRecorder()
	f.handler.List(w, onThePolicies(grants, policyOnly, "/api/projects"))
	if ids := listedIDs(t, w); len(ids) != 1 || ids[0] != reachable {
		t.Fatalf("a policy-only person: %v, want only the project their policy reaches", ids)
	}
	w = httptest.NewRecorder()
	f.handler.List(w, onThePolicies(grants, roleOnly, "/api/projects"))
	if w.Code != http.StatusOK || w.Body.String() != "[]\n" {
		t.Fatalf("an owner row and no attachment: %d %q, want nothing, not even an empty-looking count", w.Code, w.Body)
	}
	grants.err = errors.New("platform database down")
	w = httptest.NewRecorder()
	f.handler.List(w, onThePolicies(grants, policyOnly, "/api/projects"))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("unreadable policies: %d %s, want 503", w.Code, w.Body)
	}
}

func TestListProjectsReadsThePoliciesOnceWhateverTheNumberOfProjects(t *testing.T) {
	f := newContainerFixture(t, domain.OrgRoleOwner, 0)
	f.orgs.Attach(listOrgID, policyOnly)
	for i := 0; i < 200; i++ {
		addContainer(t, f, fmt.Sprintf("prj-%012x", i))
	}
	grants := &listGrants{byUser: map[string][]iam.Attachment{policyOnly: {{Managed: "ViewerAccess", Scope: iam.ScopeAll}}}}
	w := httptest.NewRecorder()
	f.handler.List(w, onThePolicies(grants, policyOnly, "/api/projects"))
	if got := len(listedIDs(t, w)); got != 200 {
		t.Fatalf("%d projects listed, want 200", got)
	}
	if reads := grants.reads.Load(); reads > 2 {
		t.Errorf("%d policy reads for 200 projects, want a constant number", reads)
	}
}

func addContainer(t *testing.T, f *containerFixture, id string) {
	t.Helper()
	project := &domain.Project{ID: id, OrgID: listOrgID, Name: listOrgName}
	if err := f.projects.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error {
		return w.CreateProject(context.Background(), project)
	}); err != nil {
		t.Fatal(err)
	}
}

type fixedHomes map[string]storage.DatabaseHome

func (h fixedHomes) DatabaseHomes(context.Context) (map[string]storage.DatabaseHome, error) {
	return h, nil
}

type failingHomes struct{}

func (failingHomes) DatabaseHomes(context.Context) (map[string]storage.DatabaseHome, error) {
	return nil, errors.New("platform database down")
}

func instanceListHandler(t *testing.T, homes DatabaseHomes, keys ...string) *ProvisioningHandler {
	t.Helper()
	store := &inMemoryInstanceStore{insts: map[string]*domain.DatabaseInstance{}}
	for _, key := range keys {
		store.insts[key] = &domain.DatabaseInstance{ProjectID: key, OrgID: listOrgID, Status: "ACTIVE"}
	}
	h := NewProvisioningHandler(service.NewProvisioningService(store, provisioner.NewFactory(), k8s.NewMockClient()), orgsWithMembers())
	h.SetDatabaseHomes(homes)
	return h
}

func TestListDatabasesWhilePoliciesDecide(t *testing.T) {
	homes := fixedHomes{
		"db-reach":  {ContainerID: "prj-aaaaaaaaaaaa", OrgID: listOrgID},
		"db-hidden": {ContainerID: "prj-bbbbbbbbbbbb", OrgID: listOrgID},
	}
	h := instanceListHandler(t, homes, "db-reach", "db-hidden")
	grants := &listGrants{byUser: map[string][]iam.Attachment{policyOnly: {viewerOn("prj-aaaaaaaaaaaa")}}}

	w := httptest.NewRecorder()
	h.ListInstances(w, onThePolicies(grants, policyOnly, "/api/provision/"))
	if ids := listedIDs(t, w); len(ids) != 1 || ids[0] != "db-reach" {
		t.Fatalf("a policy-only person: %v, want only the database their policy reaches", ids)
	}
	w = httptest.NewRecorder()
	h.ListInstances(w, onThePolicies(grants, roleOnly, "/api/provision/"))
	if w.Code != http.StatusOK || w.Body.String() != "[]\n" {
		t.Fatalf("an owner row and no attachment: %d %q, want nothing", w.Code, w.Body)
	}
}

func TestListDatabasesRefusesWhatItCannotDecide(t *testing.T) {
	grants := &listGrants{byUser: map[string][]iam.Attachment{policyOnly: {{Managed: "ViewerAccess", Scope: iam.ScopeAll}}}}
	cases := map[string]struct {
		homes  DatabaseHomes
		grants error
	}{
		"policies unreadable": {fixedHomes{}, errors.New("platform database down")},
		"homes unreadable":    {failingHomes{}, nil},
		"homes not wired":     {nil, nil},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			grants.err = tc.grants
			w := httptest.NewRecorder()
			instanceListHandler(t, tc.homes, "db-reach").ListInstances(w, onThePolicies(grants, policyOnly, "/api/provision/"))
			if w.Code != http.StatusServiceUnavailable {
				t.Errorf("%d %s, want 503 and never a shorter list", w.Code, w.Body)
			}
		})
	}
}

func TestListDatabasesReadsThePoliciesOnceWhateverTheNumberOfDatabases(t *testing.T) {
	homes := fixedHomes{}
	keys := []string{}
	for i := 0; i < 200; i++ {
		key := fmt.Sprintf("db-%03d", i)
		keys = append(keys, key)
		homes[key] = storage.DatabaseHome{ContainerID: fmt.Sprintf("prj-%012x", i), OrgID: listOrgID}
	}
	grants := &listGrants{byUser: map[string][]iam.Attachment{policyOnly: {{Managed: "ViewerAccess", Scope: iam.ScopeAll}}}}
	w := httptest.NewRecorder()
	instanceListHandler(t, homes, keys...).ListInstances(w, onThePolicies(grants, policyOnly, "/api/provision/"))
	if got := len(listedIDs(t, w)); got != 200 {
		t.Fatalf("%d databases listed, want 200", got)
	}
	if reads := grants.reads.Load(); reads > 2 {
		t.Errorf("%d policy reads for 200 databases, want a constant number", reads)
	}
}
