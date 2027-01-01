package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/abuse"
	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/imagedigest"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/planbudget"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/storagebudget"
	"github.com/go-chi/chi/v5"
)

func (f *fakeSwitcher) moved() bool { return (f.deploy != nil || f.unrecorded) && !f.notMoved }

type fakeSwitcher struct {
	unrecorded   bool
	deploy       *apphost.Deploy
	notMoved     bool
	err          error
	got          [4]string
	version      int
	origin       apphost.DeployOrigin
	calls        int
	allowRestart bool
	restarted    bool
}

func (f *fakeSwitcher) SwitchBackApp(_ context.Context, projectID, appID, deployID string, version int, origin apphost.DeployOrigin, allowRestart bool) (service.SwitchBackResult, error) {
	f.calls++
	f.allowRestart = allowRestart
	f.got = [4]string{projectID, appID, deployID}
	f.version, f.origin = version, origin
	return service.SwitchBackResult{Deploy: f.deploy, Moved: f.moved() && !f.restarted, Restarted: f.restarted, From: "dep-2", To: "dep-0"}, f.err
}

const switchBackPath = "/api/projects/" + deployHandlerProject + "/apps/app-1/switch-back"

func switchBackRouter(f *fakeSwitcher, audit *recordingAudit) chi.Router {
	h := NewAppSwitchBackHandler(f)
	if audit != nil {
		h.SetAuditLog(audit)
	}
	r := chi.NewRouter()
	r.Post("/api/projects/{projectId}/apps/{appId}/switch-back", h.SwitchBack)
	return r
}

func postSwitchBack(r chi.Router, body string) *httptest.ResponseRecorder {
	return postSwitchBackWith(r, body, "7")
}

func postSwitchBackWith(r chi.Router, body, ifMatch string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, switchBackPath, strings.NewReader(body))
	if ifMatch != "" {
		req.Header.Set("If-Match", ifMatch)
	}
	req = req.WithContext(auth.SetUser(req.Context(), &domain.User{ID: "dev-1", Active: true}))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func servedDeploy() *apphost.Deploy {
	until := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	return &apphost.Deploy{ID: "dep-1", AppID: "app-1", ProjectID: deployHandlerProject, Status: apphost.DeployStatusSucceeded,
		Spec: apphost.DeploySpec{URL: "https://web.example.com", Report: &apphost.DeployReport{Strategy: &apphost.StrategyReport{
			Kind: apphost.StrategyBlueGreen, Phase: apphost.PhaseStandby, StandbyUntil: &until, StandbyDeployID: "dep-2"}}},
		RedeployOf: "dep-0"}
}

func TestSwitchBackHandler_ReturnsTheDeployThatServesAgainAndAuditsWhoDidIt(t *testing.T) {
	f := &fakeSwitcher{deploy: servedDeploy()}
	audit := &recordingAudit{}
	rec := postSwitchBack(switchBackRouter(f, audit), `{"deployId":"dep-1"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var got struct {
		ID  string `json:"id"`
		URL string `json:"url"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got.ID != "dep-1" || got.URL != "https://web.example.com" {
		t.Errorf("body %s, %v", rec.Body, err)
	}
	if f.got != [4]string{deployHandlerProject, "app-1", "dep-1", ""} || f.origin.Actor != "dev-1" || f.version != 7 {
		t.Errorf("service got %v as %+v", f.got, f.origin)
	}
	if len(audit.entries) != 1 {
		t.Fatalf("%d audit entries, want 1", len(audit.entries))
	}
	entry := audit.entries[0]
	if entry.Action != "app.switch_back" || entry.Resource != "app" || entry.ResourceID != "app-1" || entry.ProjectID != deployHandlerProject || entry.UserID != "dev-1" {
		t.Errorf("entry %+v", entry)
	}
	for _, want := range []string{`"to":"dep-0"`, `"from":"dep-2"`, `"entry":"dep-1"`, `"outcome":"recorded"`} {
		if !strings.Contains(entry.Details, want) {
			t.Errorf("details %s lack %s", entry.Details, want)
		}
	}
}

func TestSwitchBackHandler_RefusalsAreStatusesTheCallerCanActOn(t *testing.T) {
	cases := map[string]struct {
		err  error
		code int
	}{
		"no standby":      {service.ErrSwitchBackNoStandby, http.StatusConflict},
		"expired":         {service.ErrSwitchBackExpired, http.StatusConflict},
		"deploy running":  {service.ErrSwitchBackDeployRunning, http.StatusConflict},
		"shape differs":   {service.ErrSwitchBackShapeDiffers, http.StatusConflict},
		"busy":            {service.ErrProjectOperationRunning, http.StatusConflict},
		"project busy":    {storage.ErrProjectBusy, http.StatusConflict},
		"flag off":        {service.ErrSwitchBackOff, http.StatusNotFound},
		"plan budget":     {&planbudget.Refusal{Dimension: "memory"}, http.StatusConflict},
		"invalid":         {fmt.Errorf("%w: x", service.ErrSwitchBackInvalid), http.StatusConflict},
		"too often":       {service.ErrSwitchBackTooOften, http.StatusConflict},
		"image removed":   {service.ErrRollbackImageRemoved, http.StatusUnprocessableEntity},
		"proxy app":       {abuse.ErrProxyApp, http.StatusForbidden},
		"restart refused": {service.ErrSwitchBackRestartRefused, http.StatusConflict},
		"over plan":       {service.ErrAppOverPlan, http.StatusConflict},
		"capacity":        {service.ErrAppCapacity, http.StatusServiceUnavailable},
		"no pod slots":    {service.ErrNoPodSlots, http.StatusServiceUnavailable},
		"bad image":       {fmt.Errorf("%w: x", apphost.ErrInvalidImage), http.StatusBadRequest},
		"registry rate":   {imagedigest.ErrRateLimited, http.StatusServiceUnavailable},
		"registry gone":   {imagedigest.ErrNotFound, http.StatusUnprocessableEntity},
		"registry down":   {imagedigest.ErrUnavailable, http.StatusServiceUnavailable},
		"storage budget":  {storagebudget.ErrExceeded, http.StatusConflict},
		"stale version":   {fmt.Errorf("%w: it is at version 9", apphost.ErrAppVersionConflict), http.StatusPreconditionFailed},
		"app missing":     {apphost.ErrAppNotFound, http.StatusNotFound},
		"deploy missing":  {apphost.ErrDeployNotFound, http.StatusNotFound},
		"route not saved": {fmt.Errorf("%w: x", service.ErrSwitchBackRouteNotWritten), http.StatusServiceUnavailable},
		"org suspended":   {orgguard.ErrOrgSuspended, http.StatusForbidden},
		"cluster refused": {fmt.Errorf("%w: slow", k8s.ErrAppRollout), http.StatusServiceUnavailable},
		"other":           {errors.New("database password is hunter2"), http.StatusInternalServerError},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			audit := &recordingAudit{}
			rec := postSwitchBack(switchBackRouter(&fakeSwitcher{err: tc.err}, audit), `{"deployId":"dep-1"}`)
			if rec.Code != tc.code {
				t.Fatalf("status %d, want %d: %s", rec.Code, tc.code, rec.Body)
			}
			if strings.Contains(rec.Body.String(), "hunter2") {
				t.Error("an internal error reached the caller")
			}
			if len(audit.entries) != 0 {
				t.Errorf("a refused switch back was audited as done: %+v", audit.entries)
			}
		})
	}
}

func TestSwitchBackHandler_TheBodyIsCheckedBeforeTheServiceIsAsked(t *testing.T) {
	for name, body := range map[string]string{
		"empty":         ``,
		"no deploy":     `{}`,
		"bad id":        `{"deployId":"bad!id"}`,
		"unknown field": `{"deployId":"dep-1","force":true}`,
		"not json":      `deploy`,
		"too big":       `{"deployId":"` + strings.Repeat("a", 5000) + `"}`,
	} {
		t.Run(name, func(t *testing.T) {
			f := &fakeSwitcher{deploy: servedDeploy()}
			rec := postSwitchBack(switchBackRouter(f, nil), body)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status %d: %s", rec.Code, rec.Body)
			}
			if f.calls != 0 {
				t.Error("the service was asked with a bad body")
			}
		})
	}
}

func TestSwitchBackHandler_ABadAppIdIsRefused(t *testing.T) {
	f := &fakeSwitcher{deploy: servedDeploy()}
	req := httptest.NewRequest(http.MethodPost, "/api/projects/"+deployHandlerProject+"/apps/bad!id/switch-back", strings.NewReader(`{"deployId":"dep-1"}`))
	rec := httptest.NewRecorder()
	switchBackRouter(f, nil).ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || f.calls != 0 {
		t.Fatalf("status %d, calls %d", rec.Code, f.calls)
	}
}

func TestSwitchBackHandler_ATrafficMoveIsAuditedEvenWhenTheRouteCouldNotBeWritten(t *testing.T) {
	f := &fakeSwitcher{deploy: servedDeploy(), err: fmt.Errorf("%w: x", service.ErrSwitchBackRouteNotWritten)}
	audit := &recordingAudit{}
	rec := postSwitchBack(switchBackRouter(f, audit), `{"deployId":"dep-0"}`)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d", rec.Code)
	}
	if len(audit.entries) != 1 {
		t.Fatalf("%d audit entries: traffic moved, so it is recorded", len(audit.entries))
	}
}

func TestSwitchBackHandler_ARetryThatFindsTheWorkDoneIsNotAuditedAgain(t *testing.T) {
	f := &fakeSwitcher{deploy: servedDeploy(), notMoved: true}
	audit := &recordingAudit{}
	rec := postSwitchBack(switchBackRouter(f, audit), `{"deployId":"dep-0"}`)
	if rec.Code != http.StatusOK || len(audit.entries) != 0 {
		t.Fatalf("status %d with %d audit entries", rec.Code, len(audit.entries))
	}
}

func TestSwitchBackHandler_NeedsTheVersionTheAppWasReadAt(t *testing.T) {
	for name, tc := range map[string]struct {
		ifMatch string
		code    int
	}{"missing": {"", http.StatusPreconditionRequired}, "not a number": {"abc", http.StatusBadRequest}, "zero": {"0", http.StatusBadRequest}} {
		t.Run(name, func(t *testing.T) {
			f := &fakeSwitcher{deploy: servedDeploy()}
			rec := postSwitchBackWith(switchBackRouter(f, nil), `{"deployId":"dep-0"}`, tc.ifMatch)
			if rec.Code != tc.code || f.calls != 0 {
				t.Fatalf("status %d, calls %d", rec.Code, f.calls)
			}
		})
	}
}

func TestSwitchBackHandler_AMoveThatCouldNotBeRecordedIsAuditedAsUnrecorded(t *testing.T) {
	f := &fakeSwitcher{unrecorded: true, err: errors.New("database down")}
	audit := &recordingAudit{}
	rec := postSwitchBack(switchBackRouter(f, audit), `{"deployId":"dep-0"}`)
	if rec.Code != http.StatusInternalServerError || len(audit.entries) != 1 {
		t.Fatalf("status %d, %d audit entries", rec.Code, len(audit.entries))
	}
	for _, want := range []string{`"outcome":"unrecorded"`, `"from":"dep-2"`, `"to":"dep-0"`} {
		if !strings.Contains(audit.entries[0].Details, want) {
			t.Errorf("details %s lack %s", audit.entries[0].Details, want)
		}
	}
}

func TestSwitchBackHandler_AllowRestartIsPassedOnAndARestartIsAcceptedAndAudited(t *testing.T) {
	f := &fakeSwitcher{deploy: servedDeploy(), restarted: true}
	audit := &recordingAudit{}
	rec := postSwitchBack(switchBackRouter(f, audit), `{"deployId":"dep-1","allowRestart":true}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if !f.allowRestart {
		t.Error("allowRestart did not reach the service")
	}
	if !strings.Contains(rec.Body.String(), `"restarted":true`) {
		t.Errorf("body %s lacks the restart marker", rec.Body)
	}
	if len(audit.entries) != 1 || !strings.Contains(audit.entries[0].Details, `"outcome":"restarted"`) || !strings.Contains(audit.entries[0].Details, `"entry":"dep-1"`) {
		t.Fatalf("audit %+v: a restart must be recorded as one", audit.entries)
	}
}

func TestSwitchBackHandler_WithoutAllowRestartTheServiceIsToldNo(t *testing.T) {
	f := &fakeSwitcher{deploy: servedDeploy()}
	postSwitchBack(switchBackRouter(f, nil), `{"deployId":"dep-1"}`)
	if f.allowRestart {
		t.Error("a restart was allowed by a request that did not ask")
	}
}

func TestSwitchBack_AWrongDeployIdSaysWhatIsWrong(t *testing.T) {
	w := httptest.NewRecorder()
	writeSwitchBackError(w, apphost.ErrDeployNotFound)
	if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "no deploy of this app has that id") {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}
