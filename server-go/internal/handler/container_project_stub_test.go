package handler

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// A project without a database says so, in the list and on its own page (EXC-1200).
func TestAProjectWithoutADatabaseNeverShowsARunningOne(t *testing.T) {
	f := newContainerFixture(t, "owner", 5)
	id := f.create(t)
	err := f.projects.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error {
		return w.InsertDatabase(context.Background(), &domain.DatabaseInstance{ProjectID: "stub-1", OrgID: containerOrg, NoDatabase: true, Status: "ACTIVE"}, id)
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/projects", "/api/projects/" + id + "/services"} {
		w := f.do(http.MethodGet, path, "")
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"status":"NO_DATABASE","noDatabase":true`) || strings.Contains(w.Body.String(), `"status":"ACTIVE","noDatabase"`) {
			t.Errorf("%s: %d %s", path, w.Code, w.Body)
		}
	}
}
