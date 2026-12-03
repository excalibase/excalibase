package engineproxy

import (
	"net/http"
	"strings"
	"testing"
)

// EXC-683: recreating a tenant database without NET_RAW sets the old container aside and creates the new one with the
// old one's volumes. Nothing else may take another container's volumes.

func TestCheckCreateAdmitsTheVolumesOfTheContainerARecreateSetAside(t *testing.T) {
	name := "excalibase-p1-postgres"
	create := func(from ...any) error {
		return testPolicy().CheckCreate(name, createBody(t, func(body map[string]any) { hostConfig(body)["VolumesFrom"] = from }))
	}
	if err := create(name + "-pre-recreate-1a2b3c4d5e"); err != nil {
		t.Fatalf("the container set aside by this recreate was refused: %v", err)
	}
	for what, from := range map[string][]any{
		"a platform container":           {"excalibase-provisioning"},
		"another project's database":     {"excalibase-p2-postgres-pre-recreate-1a2b3c4d5e"},
		"the live database itself":       {name},
		"a major upgrade's set-aside":    {name + "-pre-upgrade-1a2b3c4d5e"},
		"two containers":                 {name + "-pre-recreate-1a2b3c4d5e", "excalibase-provisioning"},
		"a mode on it":                   {name + "-pre-recreate-1a2b3c4d5e:rw"},
		"a short run id":                 {name + "-pre-recreate-x"},
		"a run id with a path in it":     {name + "-pre-recreate-1a2b3c4d5e/../x"},
		"an id that only starts like it": {name + "-pre-recreate-1a2b3c4d5e-extra!"},
	} {
		if err := create(from...); err == nil || !strings.Contains(err.Error(), "VolumesFrom") {
			t.Errorf("%s: %v", what, err)
		}
	}
	// A different container's create may not name this one's set-aside copy.
	other := testPolicy().CheckCreate("excalibase-p2-postgres", createBody(t, func(body map[string]any) {
		hostConfig(body)["VolumesFrom"] = []any{name + "-pre-recreate-1a2b3c4d5e"}
	}))
	if other == nil {
		t.Error("another project's database took this one's volumes")
	}
}

func TestHandlerRenamesADatabaseToTheNameARecreateSetsItAsideUnder(t *testing.T) {
	_, proxy := newProxy(t)
	for _, ok := range []string{
		"/v1.47/containers/excalibase-p1-postgres/rename?name=excalibase-p1-postgres-pre-recreate-1a2b3c4d5e",
	} {
		if resp := call(t, proxy.URL, http.MethodPost, ok, ""); resp.StatusCode != http.StatusOK {
			t.Errorf("%s = %d", ok, resp.StatusCode)
		}
	}
	for _, refused := range []string{
		"/v1.47/containers/excalibase-p1-postgres/rename?name=excalibase-p1-documentdb-pre-recreate-1a2b3c4d5e",
		"/v1.47/containers/excalibase-p1-postgres/rename?name=excalibase-p2-postgres-pre-recreate-1a2b3c4d5e",
		"/v1.47/containers/excalibase-p1-postgres/rename?name=excalibase-edge-pre-recreate-1a2b3c4d5e",
		"/v1.47/containers/excalibase-p1-postgres/rename?name=excalibase-provisioning-pre-recreate-x",
	} {
		if resp := call(t, proxy.URL, http.MethodPost, refused, ""); resp.StatusCode == http.StatusOK {
			t.Errorf("%s = %d, want refused", refused, resp.StatusCode)
		}
	}
}

func TestHandlerCreateTakesVolumesOnlyFromAStoppedManagedContainer(t *testing.T) {
	parked := "excalibase-p1-postgres-pre-recreate-1a2b3c4d5e"
	body := string(createBody(t, func(body map[string]any) { hostConfig(body)["VolumesFrom"] = []any{parked} }))
	post := func(engine *fakeEngine, proxy string) int {
		return call(t, proxy, http.MethodPost, "/v1.47/containers/create?name=excalibase-p1-postgres", body).StatusCode
	}
	engine, proxy := newProxy(t)
	engine.containers[parked] = map[string]string{"excalibase.managed": "true"}
	if code := post(engine, proxy.URL); code != http.StatusOK {
		t.Fatalf("a stopped managed container was refused: %d", code)
	}
	engine.running = map[string]bool{parked: true}
	if code := post(engine, proxy.URL); code == http.StatusOK {
		t.Error("the volumes of a running container were handed over")
	}
	engine.running = nil
	engine.containers[parked] = map[string]string{}
	if code := post(engine, proxy.URL); code == http.StatusOK {
		t.Error("the volumes of an unmanaged container were handed over")
	}
}

func TestHandlerRenameCannotMoveADatabaseToAnotherBaseNameInTwoSteps(t *testing.T) {
	_, proxy := newProxy(t)
	for _, refused := range []string{
		"/v1.47/containers/excalibase-p1-postgres/rename?name=excalibase-zzz-postgres",
		"/v1.47/containers/excalibase-p1-postgres/rename?name=excalibase-zzz-postgres-pre-upgrade-17",
	} {
		if resp := call(t, proxy.URL, http.MethodPost, refused, ""); resp.StatusCode == http.StatusOK {
			t.Errorf("%s = %d, want refused", refused, resp.StatusCode)
		}
	}
	if baseName("excalibase-a-pre-upgrade-x-postgres") == baseName("excalibase-a-pre-recreate-y-postgres") {
		t.Error("two different databases share a base name")
	}
	ok := "/v1.47/containers/excalibase-p1-postgres/rename?name=excalibase-p1-postgres-pre-upgrade-17"
	if resp := call(t, proxy.URL, http.MethodPost, ok, ""); resp.StatusCode != http.StatusOK {
		t.Errorf("a major upgrade's set-aside = %d", resp.StatusCode)
	}
}
