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

// The placeholder's row is reused by the database added to it, and by that database's deletion: only a
// settled one stands for "no database". Anything else is something the reader has to see (EXC-1200).
func TestOnlyASettledPlaceholderReadsAsNoDatabase(t *testing.T) {
	for status, want := range map[string]string{
		"ACTIVE":           "NO_DATABASE",
		"PROVISIONING":     "PROVISIONING",
		"FAILED":           "FAILED",
		"PENDING_DELETION": "PENDING_DELETION",
		"DELETING":         "DELETING",
	} {
		got := shownServices([]domain.ProjectService{{Kind: domain.ServiceDatabase, ID: "stub-1", Status: status, NoDatabase: true}})
		if got[0].Status != want {
			t.Errorf("%s reads as %s, want %s", status, got[0].Status, want)
		}
	}
}
