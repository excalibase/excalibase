package handler

import (
	"net/http"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

func TestProvision_AnUnknownDatabaseTypeAnswers400NamingIt(t *testing.T) {
	store := &inMemoryInstanceStore{insts: map[string]*domain.DatabaseInstance{}}
	orgs := fakestore.NewOrgs()
	orgs.AddOrg("org1", domain.Standard)
	r := provisionRouterWithOrgs(t, store, k8s.NewMockClient(), orgs)

	w := doRequest(r, "POST", testProvisionPath,
		`{"projectName":"p","orgId":"org1","databaseType":"ORACLE","postgresVersion":"17"}`)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `databaseType \"ORACLE\" is not supported (supported: POSTGRESQL, MYSQL)`) {
		t.Fatalf("got %d %s, want 400 naming the database type", w.Code, w.Body.String())
	}
	if len(store.insts) != 0 {
		t.Errorf("no project may be recorded: %v", store.insts)
	}
}
