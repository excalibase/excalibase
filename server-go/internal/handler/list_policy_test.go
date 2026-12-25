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
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/iam/decision"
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

// denyReachDatabase denies reading the database itself, which hides it from every list.
const denyReachDatabase = `{"version":1,"statements":[{"effect":"deny","actions":["database:Get"],"resources":["project/prj-aaaaaaaaaaaa/database/db-alert-reach"]}]}`

func (*listGrants) PolicyDocument(_ context.Context, _, policyID string, _ int) ([]byte, error) {
	switch policyID {
	case "pol-deny":
		return []byte(denyReachAlerts), nil
	case "pol-deny-db":
		return []byte(denyReachDatabase), nil
	}
	return nil, errors.New("no custom policy")
}

func viewerOn(containerID string) iam.Attachment {
	return iam.Attachment{Managed: "ViewerAccess", Scope: iam.ProjectScope(containerID)}
}

// onThePolicies is the request of the person with the real gate's policy answers on it, as the enforcing gate leaves it.
func onThePolicies(grants *listGrants, userID, path string) *http.Request {
	return onThePoliciesIn(grants, nil, userID, path)
}

// listDirectory places projects and databases for a gate that resolves the project a path names.
type listDirectory struct {
	*fakestore.Projects
	*fakestore.Orgs
}

func (listDirectory) DatabaseKey(_ context.Context, alias string) (string, bool, error) {
	return alias, true, nil
}

func onThePoliciesIn(grants *listGrants, directory decision.Directory, userID, path string) *http.Request {
	gate := enforce.New(enforce.Options{Grants: grants, Directory: directory})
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

func addDatabaseTo(t *testing.T, f *containerFixture, containerID, databaseID string) {
	t.Helper()
	inst := &domain.DatabaseInstance{ProjectID: databaseID, OrgID: listOrgID, Status: "ACTIVE"}
	if err := f.projects.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error {
		return w.InsertDatabase(context.Background(), inst, containerID)
	}); err != nil {
		t.Fatal(err)
	}
}

func deniedDatabaseFixture(t *testing.T) (*containerFixture, *listGrants) {
	t.Helper()
	f := newContainerFixture(t, domain.OrgRoleOwner, 0)
	f.orgs.Attach(listOrgID, policyOnly)
	addContainer(t, f, "prj-aaaaaaaaaaaa")
	addDatabaseTo(t, f, "prj-aaaaaaaaaaaa", "db-alert-reach")
	addDatabaseTo(t, f, "prj-aaaaaaaaaaaa", "db-open")
	grants := &listGrants{byUser: map[string][]iam.Attachment{policyOnly: {
		{Managed: "ViewerAccess", Scope: iam.ScopeAll},
		{CustomID: "pol-deny-db", Version: 1, Scope: iam.ScopeAll, DenyBearing: true},
	}}}
	return f, grants
}

func serviceIDs(t *testing.T, services []domain.ProjectService) []string {
	t.Helper()
	ids := []string{}
	for _, service := range services {
		ids = append(ids, service.ID)
	}
	return ids
}

func TestListProjectsDoesNotNameADatabaseThePoliciesHide(t *testing.T) {
	f, grants := deniedDatabaseFixture(t)
	w := httptest.NewRecorder()
	f.handler.List(w, onThePolicies(grants, policyOnly, "/api/projects"))
	var views []ContainerProjectView
	if err := json.Unmarshal(w.Body.Bytes(), &views); err != nil || len(views) != 1 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if ids := serviceIDs(t, views[0].Services); len(ids) != 1 || ids[0] != "db-open" {
		t.Fatalf("services %v, want only the database the policies do not deny", ids)
	}
}

func TestProjectServicesDoNotNameADatabaseThePoliciesHide(t *testing.T) {
	f, grants := deniedDatabaseFixture(t)
	req := onThePoliciesIn(grants, listDirectory{f.projects, f.orgs}, policyOnly, "/api/projects/prj-aaaaaaaaaaaa/services")
	rec := httptest.NewRecorder()
	f.router.ServeHTTP(rec, req)
	var services []domain.ProjectService
	if err := json.Unmarshal(rec.Body.Bytes(), &services); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if ids := serviceIDs(t, services); len(ids) != 1 || ids[0] != "db-open" {
		t.Fatalf("services %v, want only the database the policies do not deny", ids)
	}
}

// A store that cannot list the caller's orgs while the policies decide is a 503 on every list, never a shorter
// one and never a 500.
func TestListsRefuseWhenTheCallersOrgsCannotBeRead(t *testing.T) {
	down := errors.New("platform database down")
	grants := &listGrants{byUser: map[string][]iam.Attachment{policyOnly: {{Managed: "ViewerAccess", Scope: iam.ScopeAll}}}}
	failures := map[string]func(orgs *fakestore.Orgs){
		"attachments": func(orgs *fakestore.Orgs) { orgs.AttachErr = down },
		"member rows": func(orgs *fakestore.Orgs) { orgs.Err = down },
	}
	for failure, breakOrgs := range failures {
		t.Run(failure, func(t *testing.T) {
			orgs := orgsWithMembers().(*fakestore.Orgs)
			breakOrgs(orgs)
			lists := map[string]func(w *httptest.ResponseRecorder){
				"orgs": func(w *httptest.ResponseRecorder) {
					NewOrgHandler(orgs, nil).ListMyOrgs(w, onThePolicies(grants, policyOnly, "/api/orgs/"))
				},
				"projects": func(w *httptest.ResponseRecorder) {
					f := newContainerFixture(t, domain.OrgRoleOwner, 0)
					breakOrgs(f.orgs)
					f.handler.List(w, onThePolicies(grants, policyOnly, "/api/projects"))
				},
				"databases": func(w *httptest.ResponseRecorder) {
					h := instanceListHandler(t, fixedHomes{}, "db-reach")
					h.orgStore = orgs
					h.ListInstances(w, onThePolicies(grants, policyOnly, "/api/provision/"))
				},
				"alerts": func(w *httptest.ResponseRecorder) {
					h := policyAlertHandler(t, alertHomes)
					h.SetScope(noInstanceReads{}, orgs)
					h.GetActive(w, onThePolicies(grants, policyOnly, "/api/alerts/"))
				},
			}
			for name, call := range lists {
				w := httptest.NewRecorder()
				call(w)
				if w.Code != http.StatusServiceUnavailable {
					t.Errorf("%s list: %d %s, want 503", name, w.Code, w.Body)
				}
			}
		})
	}
}

// boundKey is a request from a member whose access key is bound to one project.
func boundKey(path, boundTo string) *http.Request {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	ctx := auth.SetUser(req.Context(), &domain.User{ID: roleOnly, Role: "user", Active: true})
	return req.WithContext(auth.SetToken(ctx, &domain.AccessToken{ProjectID: boundTo}))
}

// A key bound to one project names that project only, spelled as a project or as one of its databases.
func TestAKeyBoundToOneProjectListsNoOtherProject(t *testing.T) {
	f := newContainerFixture(t, domain.OrgRoleOwner, 0)
	f.orgs.AddMember(listOrgID, roleOnly, domain.OrgRoleOwner)
	own, other := "prj-aaaaaaaaaaaa", "prj-bbbbbbbbbbbb"
	addContainer(t, f, own)
	addContainer(t, f, other)
	f.projects.Hold("db-own", own, false)
	f.projects.Hold("db-other", other, false)

	for boundTo, want := range map[string]int{own: 1, "db-own": 1, "db-gone": 0, "": 2} {
		w := httptest.NewRecorder()
		f.handler.List(w, boundKey("/api/projects", boundTo))
		ids := listedIDs(t, w)
		if len(ids) != want || want == 1 && ids[0] != own {
			t.Errorf("containers for a key bound to %q: %v, want %d", boundTo, ids, want)
		}
	}
	databases := instanceListHandler(t, fixedHomes{}, "db-own", "db-other")
	for boundTo, want := range map[string]int{"db-own": 1, "db-gone": 0, "": 2} {
		w := httptest.NewRecorder()
		databases.ListInstances(w, boundKey("/api/provision/", boundTo))
		ids := listedIDs(t, w)
		if len(ids) != want || want == 1 && ids[0] != "db-own" {
			t.Errorf("databases for a key bound to %q: %v, want %d", boundTo, ids, want)
		}
	}
}
