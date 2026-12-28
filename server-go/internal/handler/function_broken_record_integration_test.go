//go:build integration

package handler

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"github.com/excalibase/provisioning-poc/internal/imagepull"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerstart"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgready"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

func startPlatformPG(t *testing.T) *sql.DB {
	t.Helper()
	ctx := context.Background()
	if err := imagepull.EnsureLocal(ctx, testimages.Postgres16Alpine); err != nil {
		t.Fatal(err)
	}
	container, err := containerstart.Start(ctx, func() (*postgres.PostgresContainer, error) {
		return postgres.Run(ctx, testimages.Postgres16Alpine, postgres.WithDatabase("platform_test"),
			postgres.WithUsername("platform"), postgres.WithPassword("broken-record-itest"), pgready.Wait())
	}, containerstart.Terminate)
	if err != nil {
		t.Fatalf("start postgres: %v", err)
	}
	t.Cleanup(func() { _ = container.Terminate(ctx) })
	dsn, err := container.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	store, err := pgstore.New(dsn)
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if err := store.RelaxOrgGuardForTests(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store.DB()
}

// EXC-1385 on a real Postgres: one record that does not decode among three good ones.
func TestBrokenRecordOnPostgres_ListedMarkedDeletedAndDeployedAgain(t *testing.T) {
	db := startPlatformPG(t)
	runtime := httptest.NewServer(&seenRuntime{})
	t.Cleanup(runtime.Close)
	h := NewFunctionHandler(edgefn.NewPostgresFunctionStore(db), edgefn.NewSecretsStore(newFakeVault()), edgefn.NewRuntimeClient(runtime.URL, ""),
		&inMemoryInstanceStore{insts: map[string]*domain.DatabaseInstance{brokenProject: {ProjectID: brokenProject, OrgID: "default"}}}, nil, testAPIBase)
	router := chi.NewRouter()
	base := "/api/projects/{projectId}/functions"
	router.Get(base, h.List)
	router.Post(base, h.Create)
	router.Get(base+"/{fnId}", h.Get)
	router.Delete(base+"/{fnId}", h.Delete)
	rig := &brokenRig{router: router, h: h}

	for _, id := range []string{"a", "b", "c", "d"} {
		if w := rig.send(t, http.MethodPost, "~", redeployOf(id)); w.Code != http.StatusCreated {
			t.Fatalf("deploy %s: %d %s", id, w.Code, w.Body.String())
		}
	}
	damage := func() { damageRecord(t, db, "b") }
	allFour := func(broken string) { assertOnlyMarked(t, rig.list(t), broken) }

	damage()
	allFour("b")
	if w := rig.send(t, http.MethodGet, "~/b", ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"broken":true`) {
		t.Errorf("read: %d %s", w.Code, w.Body.String())
	}
	if w := rig.send(t, http.MethodDelete, "~/b", ""); w.Code != http.StatusOK {
		t.Fatalf("delete: %d %s", w.Code, w.Body.String())
	}
	if w := rig.send(t, http.MethodPost, "~", redeployOf("b")); w.Code != http.StatusCreated {
		t.Fatalf("deploy again: %d %s", w.Code, w.Body.String())
	}
	allFour("")

	damage()
	if w := rig.send(t, http.MethodPost, "~", redeployOf("b")); w.Code != http.StatusCreated {
		t.Fatalf("deploy over: %d %s", w.Code, w.Body.String())
	}
	allFour("")

	// A delete and a deploy at the same moment take turns: the function ends whole or gone, never broken.
	damage()
	codes := make(chan int, 2)
	go func() { codes <- rig.send(t, http.MethodDelete, "~/b", "").Code }()
	go func() { codes <- rig.send(t, http.MethodPost, "~", redeployOf("b")).Code }()
	for range 2 {
		if code := <-codes; code != http.StatusOK && code != http.StatusCreated {
			t.Errorf("answered %d", code)
		}
	}
	if fn, ok := rig.list(t)["b"]; ok && fn.Broken {
		t.Errorf("still broken: %+v", fn)
	}
}

func damageRecord(t *testing.T, db *sql.DB, id string) {
	t.Helper()
	_, err := db.Exec(`UPDATE edge_functions SET doc = jsonb_set(doc, '{files}', '"none"') WHERE project_id = $1 AND id = $2`, brokenProject, id)
	if err != nil {
		t.Fatal(err)
	}
}
