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
	return strategyRouterOver(t, newFakeAppStore(), on, 60)
}

// strategyRouterOver is a router on a store another router already wrote, with its own flag and standby cap.
func strategyRouterOver(t *testing.T, store *fakeAppStore, on bool, standbyMax int) chi.Router {
	t.Helper()
	h := NewAppHandler(store, newFakeSources("storefront_db"), testAppRoute)
	h.SetFeatures(features.NewStatic())
	h.SetAppLimits(fakeAppLimits{limit: testAppLimit})
	h.SetStandbyMax(standbyMax)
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
	if code, _ := patchApp(t, r, created.ID, map[string]any{"deployStrategy": "linear"}); code != http.StatusBadRequest {
		t.Errorf("linear: %d", code)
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
}

func canaryRouter(t *testing.T, flags ...features.Feature) chi.Router {
	t.Helper()
	return canaryRouterOn(t, newFakeAppStore(), flags...)
}

func canaryRouterOn(t *testing.T, store *fakeAppStore, flags ...features.Feature) chi.Router {
	t.Helper()
	h := NewAppHandler(store, newFakeSources("storefront_db"), testAppRoute)
	h.SetFeatures(features.NewStatic(flags...))
	h.SetAppLimits(fakeAppLimits{limit: testAppLimit})
	r := chi.NewRouter()
	r.Route("/api/projects/{projectId}/apps", func(r chi.Router) { h.Routes(r) })
	return r
}

func TestAppStrategy_CanarySavesItsShareAndHold(t *testing.T) {
	r := canaryRouter(t)
	created := createAppForTest(t, r)
	code, body := patchApp(t, r, created.ID, map[string]any{"deployStrategy": "canary", "canaryPercent": 50, "canaryHoldMinutes": 20})
	if code != http.StatusOK || !strings.Contains(body, `"canaryPercent":50`) || !strings.Contains(body, `"canaryHoldMinutes":20`) {
		t.Fatalf("%d %s", code, body)
	}
	r = canaryRouter(t)
	other := createAppForTest(t, r)
	code, body = patchApp(t, r, other.ID, map[string]any{"deployStrategy": "canary", "canaryPercent": 10})
	if code != http.StatusBadRequest || !strings.Contains(body, "reachable") {
		t.Fatalf("a share one copy cannot give: %d %s", code, body)
	}
	code, body = patchApp(t, r, other.ID, map[string]any{"deployStrategy": "canary", "canaryHoldMinutes": 121})
	if code != http.StatusBadRequest || !strings.Contains(body, "canaryHoldMinutes") {
		t.Fatalf("a hold over two hours: %d %s", code, body)
	}
}

// patchSavedApp changes an app that was changed once since it was created.
func patchSavedApp(t *testing.T, r chi.Router, id string, body map[string]any) (int, string) {
	t.Helper()
	w := doAppRequestWithVersion(t, r, http.MethodPatch, "/api/projects/"+appTestProject+"/apps/"+id+"/", body, 2)
	return w.Code, w.Body.String()
}

// EXC-1305: leaving canary drops the stored share and hold, so the app is not stuck on it.
func TestAppStrategy_LeavingCanaryDropsTheStoredShareAndHold(t *testing.T) {
	for _, to := range []string{"", "rolling", "blue-green"} {
		t.Run("to "+to, func(t *testing.T) {
			r := canaryRouter(t)
			created := createAppForTest(t, r)
			patchApp(t, r, created.ID, map[string]any{"deployStrategy": "canary", "canaryPercent": 50, "canaryHoldMinutes": 20})
			code, body := patchSavedApp(t, r, created.ID, map[string]any{"deployStrategy": to})
			if code != http.StatusOK || strings.Contains(body, "canaryPercent") || strings.Contains(body, "canaryHoldMinutes") {
				t.Fatalf("%d %s", code, body)
			}
		})
	}
}

func TestAppStrategy_CanaryValuesNamedWithAnotherStrategyAreRefused(t *testing.T) {
	for _, field := range []string{"canaryPercent", "canaryHoldMinutes"} {
		t.Run(field, func(t *testing.T) {
			r := canaryRouter(t)
			created := createAppForTest(t, r)
			patchApp(t, r, created.ID, map[string]any{"deployStrategy": "canary", "canaryPercent": 50, "canaryHoldMinutes": 20})
			code, body := patchSavedApp(t, r, created.ID, map[string]any{"deployStrategy": "rolling", field: 10})
			if code != http.StatusBadRequest || !strings.Contains(body, "apply only to deployStrategy canary") {
				t.Fatalf("%d %s", code, body)
			}
		})
	}
}

// A change that does not name the strategy, or names canary again, keeps what was saved.
func TestAppStrategy_CanaryValuesStayWhileTheStrategyStaysCanary(t *testing.T) {
	r := canaryRouter(t)
	created := createAppForTest(t, r)
	patchApp(t, r, created.ID, map[string]any{"deployStrategy": "canary", "canaryPercent": 50, "canaryHoldMinutes": 20})
	for i, change := range []map[string]any{{"port": 9090}, {"deployStrategy": "canary"}} {
		w := doAppRequestWithVersion(t, r, http.MethodPatch, "/api/projects/"+appTestProject+"/apps/"+created.ID+"/", change, 2+i)
		code, body := w.Code, w.Body.String()
		if code != http.StatusOK || !strings.Contains(body, `"canaryPercent":50`) || !strings.Contains(body, `"canaryHoldMinutes":20`) {
			t.Fatalf("%v: %d %s", change, code, body)
		}
	}
}
