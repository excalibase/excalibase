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

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/go-chi/chi/v5"
)

type fakeSwitcher struct {
	deploy *apphost.Deploy
	err    error
	got    [4]string
	origin apphost.DeployOrigin
	calls  int
}

func (f *fakeSwitcher) SwitchBackApp(_ context.Context, projectID, appID, deployID string, origin apphost.DeployOrigin) (*apphost.Deploy, error) {
	f.calls++
	f.got = [4]string{projectID, appID, deployID}
	f.origin = origin
	return f.deploy, f.err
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
	req := httptest.NewRequest(http.MethodPost, switchBackPath, strings.NewReader(body))
	req = req.WithContext(auth.SetUser(req.Context(), &domain.User{ID: "dev-1", Active: true}))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func servedDeploy() *apphost.Deploy {
	until := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	return &apphost.Deploy{ID: "dep-1", AppID: "app-1", ProjectID: deployHandlerProject, Status: apphost.DeployStatusSucceeded,
		Spec: apphost.DeploySpec{URL: "https://web.example.com", Report: &apphost.DeployReport{Strategy: &apphost.StrategyReport{
			Kind: apphost.StrategyBlueGreen, Phase: apphost.PhaseStandby, StandbyUntil: &until, StandbyDeployID: "dep-2"}}}}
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
	if f.got != [4]string{deployHandlerProject, "app-1", "dep-1", ""} || f.origin.Actor != "dev-1" {
		t.Errorf("service got %v as %+v", f.got, f.origin)
	}
	if len(audit.entries) != 1 {
		t.Fatalf("%d audit entries, want 1", len(audit.entries))
	}
	entry := audit.entries[0]
	if entry.Action != "app.switch_back" || entry.Resource != "app" || entry.ResourceID != "app-1" || entry.ProjectID != deployHandlerProject || entry.UserID != "dev-1" {
		t.Errorf("entry %+v", entry)
	}
	for _, want := range []string{`"to":"dep-1"`, `"from":"dep-2"`} {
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
		"app missing":     {apphost.ErrAppNotFound, http.StatusNotFound},
		"deploy missing":  {apphost.ErrDeployNotFound, http.StatusNotFound},
		"route not saved": {fmt.Errorf("%w: x", service.ErrSwitchBackRouteNotWritten), http.StatusBadGateway},
		"org suspended":   {orgguard.ErrOrgSuspended, http.StatusForbidden},
		"cluster refused": {fmt.Errorf("%w: slow", k8s.ErrAppRollout), http.StatusBadGateway},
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
