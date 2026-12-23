package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// A project without a database is held by a placeholder row. Deleting the project deletes it as any
// other project is: with the waiting time, or at once when asked and confirmed (EXC-426, EXC-1111).

const placeholderID = "proj-stub"

type placeholderRig struct {
	*containerFixture
	store        *storage.FileSystemStore
	id           string
	provisioning *ProvisioningHandler
}

func newPlaceholderRig(t *testing.T, role string, row domain.DatabaseInstance) *placeholderRig {
	t.Helper()
	store, _ := storage.NewFileSystemStore(t.TempDir())
	mock := k8s.NewMockClient()
	svc := service.NewProvisioningService(store, provisioner.NewFactory(provisioner.NewPostgreSQLProvisioner(mock, "")), mock)
	svc.SetVault(newFakeVault())
	orgs := fakestore.NewOrgs()
	orgs.AddOrg(containerOrg, domain.Free)
	svc.SetOrgStore(orgs)
	withBackupTarget(t, svc)
	creds := &domain.S3Credentials{AccessKeyID: "k", SecretAccessKey: "s", Bucket: "b"}
	svc.SetBackupPurger(service.NewBackupPurger(service.StaticBackupStorage(creds), "backups/",
		func(_ context.Context, _ *domain.S3Credentials) (service.ObjectDeleter, error) {
			return &recordingDeleter{}, nil
		}))
	f := newContainerFixture(t, role, 0)
	provisioning := NewProvisioningHandler(svc, nil)
	f.handler.SetDatabaseAdder(provisioning)
	project := &domain.Project{OrgID: containerOrg, Name: "Shop", Status: domain.ProjectActive}
	row.ProjectID, row.OrgID, row.Status = placeholderID, containerOrg, "ACTIVE"
	row.DeploymentMode, row.Namespace = domain.ModeK8s, containerOrg+"-"+placeholderID
	if err := f.projects.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error {
		if err := w.CreateProjectWithinLimit(context.Background(), project, 0); err != nil {
			return err
		}
		return w.InsertDatabase(context.Background(), &row, project.ID)
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Create(&row); err != nil {
		t.Fatal(err)
	}
	return &placeholderRig{containerFixture: f, store: store, id: project.ID, provisioning: provisioning}
}

func (g *placeholderRig) delete(query, body string) *httptest.ResponseRecorder {
	return g.do(http.MethodDelete, "/api/projects/"+g.id+query, body)
}

func (g *placeholderRig) row() *domain.DatabaseInstance {
	inst, _ := g.store.FindByProjectID(placeholderID)
	return inst
}

func TestDeletingAProjectWithoutADatabaseSchedulesItLikeAnyOther(t *testing.T) {
	for query, deletesBackups := range map[string]bool{"": false, "?keep_backups=false": true} {
		g := newPlaceholderRig(t, domain.OrgRoleAdmin, domain.DatabaseInstance{NoDatabase: true})

		w := g.delete(query, "")

		if w.Code != http.StatusAccepted || !strings.Contains(w.Body.String(), `"projectId":"`+placeholderID+`"`) || !strings.Contains(w.Body.String(), "deletionDueAt") {
			t.Fatalf("%q: %d %s, want 202 with the id a cancel takes and the due date", query, w.Code, w.Body)
		}
		row := g.row()
		if row == nil || row.Status != string(domain.StatusPendingDeletion) || row.DeletionDeleteBackups != deletesBackups {
			t.Fatalf("%q: row %+v, want scheduled, delete backups %v", query, row, deletesBackups)
		}
	}
}

func TestDeletingAProjectWithoutADatabaseAtOnceNeedsItsIdTyped(t *testing.T) {
	g := newPlaceholderRig(t, domain.OrgRoleAdmin, domain.DatabaseInstance{NoDatabase: true})

	if w := g.delete("", `{"deleteNow":true,"confirm":"something-else"}`); w.Code != http.StatusBadRequest || g.row() == nil || g.row().Status != "ACTIVE" {
		t.Fatalf("a wrong id: %d %s", w.Code, w.Body)
	}
	w := g.delete("", `{"deleteNow":true,"confirm":"`+g.id+`"}`)

	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"DELETED"`) || g.row() != nil {
		t.Fatalf("delete now: %d %s, row %+v", w.Code, w.Body, g.row())
	}
}

func TestOnlyThePlaceholderOfAProjectWithoutADatabaseIsDeletedThisWay(t *testing.T) {
	protected := true
	for name, tc := range map[string]struct {
		role string
		row  domain.DatabaseInstance
		want int
	}{
		"a project with a database": {domain.OrgRoleAdmin, domain.DatabaseInstance{DBType: domain.PostgreSQL}, http.StatusConflict},
		"deletion protection":       {domain.OrgRoleAdmin, domain.DatabaseInstance{NoDatabase: true, DeletionProtection: &protected}, http.StatusBadRequest},
		"a viewer":                  {domain.OrgRoleViewer, domain.DatabaseInstance{NoDatabase: true}, http.StatusForbidden},
	} {
		g := newPlaceholderRig(t, tc.role, tc.row)

		w := g.delete("", "")

		if name == "deletion protection" && !strings.Contains(w.Body.String(), "protection") {
			t.Errorf("%s: refused for another reason: %s", name, w.Body)
		}
		if w.Code != tc.want || g.row() == nil || g.row().Status != "ACTIVE" {
			t.Errorf("%s: %d %s, row %+v; want %d and nothing changed", name, w.Code, w.Body, g.row(), tc.want)
		}
	}
}

func TestDeletingAProjectWithAnUnreadableBodyChangesNothing(t *testing.T) {
	g := newPlaceholderRig(t, domain.OrgRoleAdmin, domain.DatabaseInstance{NoDatabase: true})

	if w := g.delete("", `{"deleteNow":`); w.Code != http.StatusBadRequest || g.row().Status != "ACTIVE" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

// The answer's id is the one the cancel route takes: a caller keeps the project with what they were given.
func TestTheIdAScheduledDeleteAnswersWithCancelsIt(t *testing.T) {
	g := newPlaceholderRig(t, domain.OrgRoleAdmin, domain.DatabaseInstance{NoDatabase: true})
	var answer struct{ ProjectID string }
	if err := json.Unmarshal(g.delete("", "").Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	router.Route("/api/provision", g.provisioning.Routes)

	w := doRequest(router, http.MethodPost, "/api/provision/"+answer.ProjectID+"/deletion/cancel", "")

	if w.Code != http.StatusOK || g.row().Status == string(domain.StatusPendingDeletion) {
		t.Fatalf("cancel with %q: %d %s, row %s", answer.ProjectID, w.Code, w.Body, g.row().Status)
	}
}

func TestDeleteWithoutDatabaseLeavesOtherProjectsAloneAndReportsAnUnreadableRow(t *testing.T) {
	g := newPlaceholderRig(t, domain.OrgRoleAdmin, domain.DatabaseInstance{NoDatabase: true})
	database := func(id string) domain.ProjectService {
		return domain.ProjectService{ID: id, Kind: domain.ServiceDatabase}
	}
	for name, tc := range map[string]struct {
		services []domain.ProjectService
		handled  bool
	}{
		"no database":    {nil, false},
		"two databases":  {[]domain.ProjectService{database(placeholderID), database("proj-other")}, false},
		"unreadable row": {[]domain.ProjectService{database("proj-gone")}, true},
	} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodDelete, "/api/projects/"+g.id, nil)

		handled := g.provisioning.DeleteWithoutDatabase(w, r, tc.services, storage.KeepBackups)

		if handled != tc.handled || (handled && w.Code != http.StatusInternalServerError) || g.row() == nil {
			t.Errorf("%s: handled %v, %d %s", name, handled, w.Code, w.Body)
		}
	}
}
