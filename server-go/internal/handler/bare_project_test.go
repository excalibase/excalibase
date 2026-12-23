package handler

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// POST /api/projects makes what Studio's database-less create makes: the container and its row, so that
// Studio opens it instead of answering "Project not found".
func TestCreateProjectMakesTheRowStudioMakes(t *testing.T) {
	f := newContainerAddFixture(t, domain.OrgRoleAdmin)
	*f.mirror = true
	f.router.Post("/api/projects", f.handler.Create)

	w := f.as(&domain.User{ID: containerUser, Role: "user"}, http.MethodPost, "/api/projects", containerCreate, "")
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	var view ContainerProjectView
	if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	rows, err := f.store.FindAll()
	if err != nil || len(rows) != 1 || !rows[0].NoDatabase || rows[0].Status != "ACTIVE" || rows[0].ProjectName != "Shop" {
		t.Fatalf("rows %+v %v, want one active database-less row", rows, err)
	}
	if !domain.IsContainerID(view.ID) || view.Name != "Shop" {
		t.Fatalf("answer %+v", view)
	}
	// Its first database fills that row and keeps the project's name.
	added := f.post(view.ID, `{"databaseType":"POSTGRESQL","postgresVersion":"17"}`, "")
	if added.Code != http.StatusOK || decodeAdded(t, added).ProjectID != rows[0].ProjectID {
		t.Fatalf("add: %d %s", added.Code, added.Body)
	}
}
