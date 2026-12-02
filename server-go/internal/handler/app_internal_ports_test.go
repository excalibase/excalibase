package handler

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

func TestAppCreateStoresItsInternalPorts(t *testing.T) {
	r, _ := setupAppRouter(t)
	body := validAppBody()
	body["internalPorts"] = []map[string]any{{"port": 6379, "protocol": "TCP"}}
	w := doAppRequest(t, r, http.MethodPost, "/api/projects/"+appTestProject+"/apps/", body)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	want := []apphost.InternalPort{{Port: 6379, Protocol: "TCP"}}
	if got := decodeApp(t, w).InternalPorts; !reflect.DeepEqual(got, want) {
		t.Fatalf("internal ports = %+v, want %+v", got, want)
	}
}

func TestAppCreateRefusesABadInternalPort(t *testing.T) {
	r, _ := setupAppRouter(t)
	for _, ports := range [][]map[string]any{
		{{"port": 8080, "protocol": "TCP"}},
		{{"port": 6379, "protocol": "UDP"}},
		{{"port": 6379}},
		{{"port": 80, "protocol": "TCP"}},
	} {
		body := validAppBody()
		body["internalPorts"] = ports
		if w := doAppRequest(t, r, http.MethodPost, "/api/projects/"+appTestProject+"/apps/", body); w.Code != http.StatusBadRequest {
			t.Errorf("%v: status %d, want 400", ports, w.Code)
		}
	}
}

func TestAppUpdateReplacesOrKeepsTheInternalPorts(t *testing.T) {
	r, _ := setupAppRouter(t)
	created := createAppForTest(t, r)
	path := "/api/projects/" + appTestProject + "/apps/" + created.ID + "/"

	w := doAppRequest(t, r, http.MethodPatch, path, map[string]any{"internalPorts": []map[string]any{{"port": 9092, "protocol": "TCP"}}})
	if w.Code != http.StatusOK || len(decodeApp(t, w).InternalPorts) != 1 {
		t.Fatalf("set: %d %s", w.Code, w.Body)
	}
	w = doAppRequestWithVersion(t, r, http.MethodPatch, path, map[string]any{"image": "ghcr.io/acme/storefront:1.5.0"}, 2)
	if got := decodeApp(t, w).InternalPorts; len(got) != 1 || got[0].Port != 9092 {
		t.Fatalf("an omitted field must keep the stored ports, got %+v", got)
	}
	w = doAppRequestWithVersion(t, r, http.MethodPatch, path, map[string]any{"internalPorts": []map[string]any{}}, 3)
	if got := decodeApp(t, w).InternalPorts; len(got) != 0 {
		t.Fatalf("an empty list must clear the ports, got %+v", got)
	}
}

// An internal service (EXC-525) is created without an HTTP port and has no URL.
func TestAppCreateInternalServiceHasNoURL(t *testing.T) {
	r, _ := setupAppRouter(t)
	body := validAppBody()
	delete(body, "port")
	delete(body, "healthCheckPath")
	body["internal"] = true
	body["internalPorts"] = []map[string]any{{"port": 6379, "protocol": "TCP"}}
	w := doAppRequest(t, r, http.MethodPost, "/api/projects/"+appTestProject+"/apps/", body)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	app := decodeApp(t, w)
	if !app.Internal || app.Port != 0 {
		t.Fatalf("stored %+v", app)
	}
	if strings.Contains(w.Body.String(), `"url"`) {
		t.Errorf("an internal service has no URL: %s", w.Body)
	}
}

func TestAppUpdateTurnsAPublicAppIntoAnInternalService(t *testing.T) {
	r, _ := setupAppRouter(t)
	created := createAppForTest(t, r)
	path := "/api/projects/" + appTestProject + "/apps/" + created.ID + "/"
	w := doAppRequest(t, r, http.MethodPatch, path, map[string]any{
		"internal": true, "port": 0, "healthCheckPath": "",
		"internalPorts": []map[string]any{{"port": 6379, "protocol": "TCP"}},
	})
	if w.Code != http.StatusOK || !decodeApp(t, w).Internal {
		t.Fatalf("update: %d %s", w.Code, w.Body)
	}
	w = doAppRequestWithVersion(t, r, http.MethodPatch, path, map[string]any{"internalPorts": []map[string]any{}}, 2)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("an internal service without ports must be refused: %d %s", w.Code, w.Body)
	}
}

func TestAppRefusesAHealthPathOnAnInternalService(t *testing.T) {
	r, _ := setupAppRouter(t)
	collection := "/api/projects/" + appTestProject + "/apps/"
	body := validAppBody()
	delete(body, "port")
	body["internal"] = true
	body["internalPorts"] = []map[string]any{{"port": 6379, "protocol": "TCP"}}
	body["healthCheckPath"] = "/ready"
	if w := doAppRequest(t, r, http.MethodPost, collection, body); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "no HTTP port") {
		t.Fatalf("create with a path: %d %s", w.Code, w.Body)
	}

	created := createAppForTest(t, r)
	path := collection + created.ID + "/"
	toInternal := map[string]any{"internal": true, "port": 0, "internalPorts": []map[string]any{{"port": 6379, "protocol": "TCP"}}}
	if w := doAppRequest(t, r, http.MethodPatch, path, toInternal); w.Code != http.StatusBadRequest {
		t.Fatalf("turning internal while keeping the stored path must be refused: %d %s", w.Code, w.Body)
	}
	toInternal["healthCheckPath"] = ""
	if w := doAppRequest(t, r, http.MethodPatch, path, toInternal); w.Code != http.StatusOK {
		t.Fatalf("clearing the path while turning internal: %d %s", w.Code, w.Body)
	}
	w := doAppRequestWithVersion(t, r, http.MethodPatch, path, map[string]any{"healthCheckPath": "/ready"}, 2)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("setting a path on an internal service must be refused: %d %s", w.Code, w.Body)
	}
}

// A Studio edit of a template-made internal service sends an empty health path; it must not wipe /ready.
func TestApplyAppUpdateKeepsAnInternalServicesHealthPathWhenSentEmpty(t *testing.T) {
	empty := ""
	app := &apphost.App{Internal: true, HealthCheckPath: "/ready"}
	applyAppUpdate(app, appUpdateRequest{HealthCheckPath: &empty})
	if app.HealthCheckPath != "/ready" {
		t.Fatalf("health path = %q, want /ready", app.HealthCheckPath)
	}
	becomesPublic := false
	turned := &apphost.App{Internal: true, HealthCheckPath: "/ready"}
	applyAppUpdate(turned, appUpdateRequest{Internal: &becomesPublic, HealthCheckPath: &empty})
	if turned.HealthCheckPath != "" {
		t.Fatalf("an internal service turned public with an empty path must clear it, got %q", turned.HealthCheckPath)
	}
	public := &apphost.App{HealthCheckPath: "/healthz"}
	applyAppUpdate(public, appUpdateRequest{HealthCheckPath: &empty})
	if public.HealthCheckPath != "" {
		t.Fatalf("a public app can still clear its path, got %q", public.HealthCheckPath)
	}
}

// Studio sends the stored path back unchanged when it edits a template-made internal service.
func TestRefusesInternalHealthPathAllowsTheStoredPathBack(t *testing.T) {
	stored := apphost.App{Internal: true, HealthCheckPath: "/ready"}
	same := "/ready"
	other := "/other"
	if refusesInternalHealthPath(&stored, appUpdateRequest{HealthCheckPath: &same}, true, "/ready") {
		t.Fatal("the stored path sent back must pass")
	}
	if !refusesInternalHealthPath(&stored, appUpdateRequest{HealthCheckPath: &other}, true, "/ready") {
		t.Fatal("a different path must be refused")
	}
}
