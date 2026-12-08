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
	if on {
		h.SetFeatures(features.NewStatic(features.AppBlueGreen))
	} else {
		h.SetFeatures(features.NewStatic())
	}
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
	flagOff := strategyRouter(t, false)
	if w := doAppRequest(t, flagOff, http.MethodPost, "/api/projects/"+appTestProject+"/apps/", body); w.Code != http.StatusBadRequest {
		t.Fatalf("create with the flag off: %d %s", w.Code, w.Body)
	}
}

// Studio sends every deploy setting on each save; an app that saved blue-green while it was on must stay editable.
func TestAppStrategy_AnUnchangedSettingIsNotRefusedAfterTheInstallSwitchesItOff(t *testing.T) {
	store := newFakeAppStore()
	on := strategyRouterOver(t, store, true, 60)
	created := createAppForTest(t, on)
	if code, body := patchApp(t, on, created.ID, map[string]any{"deployStrategy": "blue-green", "standbyMinutes": 45}); code != http.StatusOK {
		t.Fatalf("setup: %d %s", code, body)
	}
	off := strategyRouterOver(t, store, false, 30)
	version := 2
	patch := func(body map[string]any) int {
		w := doAppRequestWithVersion(t, off, http.MethodPatch, "/api/projects/"+appTestProject+"/apps/"+created.ID+"/", body, version)
		if w.Code == http.StatusOK {
			version++
		}
		return w.Code
	}
	saved := map[string]any{"deployStrategy": "blue-green", "standbyMinutes": 45, "preDeployCommand": []string{"migrate"}}
	if code := patch(saved); code != http.StatusOK {
		t.Fatalf("saving deploy checks with the strategy unchanged: %d", code)
	}
	if code := patch(map[string]any{"standbyMinutes": 46}); code != http.StatusBadRequest {
		t.Errorf("a standby raised past the cap was accepted: %d", code)
	}
	if code := patch(map[string]any{"deployStrategy": "rolling"}); code != http.StatusOK {
		t.Errorf("moving back to rolling: %d", code)
	}
	if code := patch(map[string]any{"deployStrategy": "blue-green"}); code != http.StatusBadRequest {
		t.Errorf("moving to blue-green with the flag off: %d", code)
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

func TestAppStrategy_CanaryIsRefusedWhileItsFlagIsOff(t *testing.T) {
	r := canaryRouter(t, features.AppBlueGreen)
	created := createAppForTest(t, r)
	code, body := patchApp(t, r, created.ID, map[string]any{"deployStrategy": "canary"})
	if code != http.StatusBadRequest || !strings.Contains(body, "strategy-unavailable") {
		t.Fatalf("%d %s", code, body)
	}
}

func TestAppStrategy_CanarySavesItsShareAndHold(t *testing.T) {
	r := canaryRouter(t, features.AppBlueGreen, features.AppCanary)
	created := createAppForTest(t, r)
	code, body := patchApp(t, r, created.ID, map[string]any{"deployStrategy": "canary", "canaryPercent": 50, "canaryHoldMinutes": 20})
	if code != http.StatusOK || !strings.Contains(body, `"canaryPercent":50`) || !strings.Contains(body, `"canaryHoldMinutes":20`) {
		t.Fatalf("%d %s", code, body)
	}
	r = canaryRouter(t, features.AppBlueGreen, features.AppCanary)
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
