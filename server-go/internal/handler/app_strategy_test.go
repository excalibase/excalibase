package handler

import (
	"net/http"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/features"
)

func strategyRouter(t *testing.T, on bool) chi.Router {
	t.Helper()
	h := NewAppHandler(newFakeAppStore(), newFakeSources("storefront_db"), testAppRoute)
	if on {
		h.SetFeatures(features.NewStatic(features.AppBlueGreen))
	} else {
		h.SetFeatures(features.NewStatic())
	}
	h.SetAppLimits(fakeAppLimits{limit: testAppLimit})
	h.SetStandbyMax(60)
	r := chi.NewRouter()
	r.Route("/api/projects/{projectId}/apps", func(r chi.Router) { h.Routes(r) })
	return r
}

func patchApp(t *testing.T, r chi.Router, id string, body map[string]any) (int, string) {
	t.Helper()
	w := doAppRequest(t, r, http.MethodPatch, "/api/projects/"+appTestProject+"/apps/"+id+"/", body)
	return w.Code, w.Body.String()
}

func TestAppStrategy_BlueGreenIsSavedWhenTheFlagIsOn(t *testing.T) {
	r := strategyRouter(t, true)
	created := createAppForTest(t, r)
	code, body := patchApp(t, r, created.ID, map[string]any{"deployStrategy": "blue-green", "standbyMinutes": 20})
	if code != http.StatusOK || !strings.Contains(body, `"deployStrategy":"blue-green"`) || !strings.Contains(body, `"standbyMinutes":20`) {
		t.Fatalf("%d %s", code, body)
	}
}

func TestAppStrategy_RefusedAsUnavailableWhileTheFlagIsOff(t *testing.T) {
	r := strategyRouter(t, false)
	created := createAppForTest(t, r)
	code, body := patchApp(t, r, created.ID, map[string]any{"deployStrategy": "blue-green"})
	if code != http.StatusBadRequest || !strings.Contains(body, "strategy-unavailable") {
		t.Fatalf("%d %s", code, body)
	}
}

func TestAppStrategy_RollingAndClearingAreAlwaysAllowed(t *testing.T) {
	for _, value := range []string{"rolling", ""} {
		r := strategyRouter(t, false)
		created := createAppForTest(t, r)
		if code, body := patchApp(t, r, created.ID, map[string]any{"deployStrategy": value}); code != http.StatusOK {
			t.Errorf("%q: %d %s", value, code, body)
		}
	}
}

func TestAppStrategy_StandbyAboveThePlatformMaximumIsRefused(t *testing.T) {
	r := strategyRouter(t, true)
	created := createAppForTest(t, r)
	code, body := patchApp(t, r, created.ID, map[string]any{"deployStrategy": "blue-green", "standbyMinutes": 61})
	if code != http.StatusBadRequest || !strings.Contains(body, "60") {
		t.Fatalf("%d %s", code, body)
	}
}

func TestAppStrategy_AnUnknownStrategyAndABlueGreenDiskAppAreRefused(t *testing.T) {
	r := strategyRouter(t, true)
	created := createAppForTest(t, r)
	if code, _ := patchApp(t, r, created.ID, map[string]any{"deployStrategy": "canary"}); code != http.StatusBadRequest {
		t.Errorf("canary: %d", code)
	}
	code, body := patchApp(t, r, created.ID, map[string]any{"deployStrategy": "blue-green", "replicas": 1, "disk": map[string]any{"mountPath": "/data", "size": "1Gi"}})
	if code != http.StatusBadRequest {
		t.Errorf("disk: %d %s", code, body)
	}
}

func TestAppStrategy_CreateTakesTheSettingsToo(t *testing.T) {
	r := strategyRouter(t, true)
	body := validAppBody()
	body["deployStrategy"] = "blue-green"
	body["standbyMinutes"] = 5
	w := doAppRequest(t, r, http.MethodPost, "/api/projects/"+appTestProject+"/apps/", body)
	if w.Code != http.StatusCreated && w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if !strings.Contains(w.Body.String(), `"deployStrategy":"blue-green"`) {
		t.Fatalf("%s", w.Body)
	}
	flagOff := strategyRouter(t, false)
	if w := doAppRequest(t, flagOff, http.MethodPost, "/api/projects/"+appTestProject+"/apps/", body); w.Code != http.StatusBadRequest {
		t.Fatalf("create with the flag off: %d %s", w.Code, w.Body)
	}
}
