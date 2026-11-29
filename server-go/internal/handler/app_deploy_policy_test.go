package handler

import (
	"net/http"
	"slices"
	"testing"
)

func appURL(id string) string { return "/api/projects/" + appTestProject + "/apps/" + id + "/" }

func TestAppCreateStoresThePreDeployCommandAndTheTimeouts(t *testing.T) {
	r, _ := setupAppRouter(t)
	body := validAppBody()
	body["preDeployCommand"] = []string{"migrate", "up"}
	body["preDeployTimeoutSeconds"] = 120
	body["deployTimeoutSeconds"] = 600
	w := doAppRequest(t, r, http.MethodPost, "/api/projects/"+appTestProject+"/apps/", body)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	app := decodeApp(t, w)
	if !slices.Equal(app.PreDeployCommand, []string{"migrate", "up"}) || app.PreDeployTimeoutSeconds != 120 || app.DeployTimeoutSeconds != 600 {
		t.Fatalf("stored %+v", app)
	}
}

func TestAppUpdateChangesAndClearsThePreDeployPolicy(t *testing.T) {
	r, _ := setupAppRouter(t)
	created := createAppForTest(t, r)
	w := doAppRequestWithVersion(t, r, http.MethodPatch, appURL(created.ID), map[string]any{
		"preDeployCommand": []string{"migrate"}, "deployTimeoutSeconds": 300, "preDeployTimeoutSeconds": 60}, created.Version)
	if w.Code != http.StatusOK {
		t.Fatalf("patch: %d %s", w.Code, w.Body.String())
	}
	app := decodeApp(t, w)
	if !slices.Equal(app.PreDeployCommand, []string{"migrate"}) || app.DeployTimeoutSeconds != 300 || app.PreDeployTimeoutSeconds != 60 {
		t.Fatalf("updated %+v", app)
	}
	untouched := doAppRequestWithVersion(t, r, http.MethodPatch, appURL(created.ID), map[string]any{"replicas": 2}, app.Version)
	if got := decodeApp(t, untouched); !slices.Equal(got.PreDeployCommand, []string{"migrate"}) || got.DeployTimeoutSeconds != 300 {
		t.Errorf("a field that was not sent must keep its value, got %+v", got)
	}
	next := decodeApp(t, untouched)
	cleared := doAppRequestWithVersion(t, r, http.MethodPatch, appURL(created.ID), map[string]any{
		"preDeployCommand": []string{}, "deployTimeoutSeconds": 0, "preDeployTimeoutSeconds": 0}, next.Version)
	got := decodeApp(t, cleared)
	if len(got.PreDeployCommand) != 0 || got.DeployTimeoutSeconds != 0 || got.PreDeployTimeoutSeconds != 0 {
		t.Errorf("sending empty and zero must clear them, got %+v", got)
	}
}

func TestAppRefusesBadDeployPolicy(t *testing.T) {
	cases := []map[string]any{
		{"deployTimeoutSeconds": 5},
		{"deployTimeoutSeconds": 99999},
		{"preDeployTimeoutSeconds": 99999},
		{"preDeployCommand": []string{"migrate", ""}},
	}
	for _, body := range cases {
		r, _ := setupAppRouter(t)
		created := createAppForTest(t, r)
		if w := doAppRequestWithVersion(t, r, http.MethodPatch, appURL(created.ID), body, created.Version); w.Code != http.StatusBadRequest {
			t.Errorf("%v: got %d, want 400 (%s)", body, w.Code, w.Body.String())
		}
		create := validAppBody()
		for k, v := range body {
			create[k] = v
		}
		create["name"] = "other"
		if w := doAppRequest(t, r, http.MethodPost, "/api/projects/"+appTestProject+"/apps/", create); w.Code != http.StatusBadRequest {
			t.Errorf("create %v: got %d, want 400", body, w.Code)
		}
	}
}
