package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/go-chi/chi/v5"
)

type fakeCanaries struct {
	err      error
	got      [3]string
	version  int
	promoted int
	// reads are the deploys GetDeploy answers, in order, the last one for ever.
	reads   []*apphost.Deploy
	aborted int
}

func (f *fakeCanaries) PromoteCanary(_ context.Context, projectID, appID, deployID string, version int) (*apphost.Deploy, error) {
	f.promoted++
	f.got, f.version = [3]string{projectID, appID, deployID}, version
	if f.err != nil {
		return nil, f.err
	}
	return &apphost.Deploy{ID: deployID, AppID: appID, ProjectID: projectID, Status: apphost.DeployStatusCanary,
		Spec: apphost.DeploySpec{Report: &apphost.DeployReport{Strategy: &apphost.StrategyReport{Phase: apphost.PhasePromoting, PromoteAt: &time.Time{}}}}}, nil
}

func (f *fakeCanaries) GetDeploy(string, string, string) (*apphost.Deploy, error) {
	next := f.reads[0]
	if len(f.reads) > 1 {
		f.reads = f.reads[1:]
	}
	return next, nil
}

func (f *fakeCanaries) AbortCanary(_ context.Context, projectID, appID, deployID string) (*apphost.Deploy, error) {
	f.aborted++
	f.got = [3]string{projectID, appID, deployID}
	if f.err != nil {
		return nil, f.err
	}
	return &apphost.Deploy{ID: deployID, AppID: appID, ProjectID: projectID, Status: apphost.DeployStatusAborted}, nil
}

const canaryDeployPath = "/api/projects/" + deployHandlerProject + "/apps/app-1/deploys/dep-9/"

func canaryRouterWith(f *fakeCanaries, audit *recordingAudit) chi.Router {
	h := NewAppCanaryHandler(f)
	h.waitPoll = time.Millisecond
	if audit != nil {
		h.SetAuditLog(audit)
	}
	r := chi.NewRouter()
	r.Post("/api/projects/{projectId}/apps/{appId}/deploys/{deployId}/promote", h.Promote)
	r.Post("/api/projects/{projectId}/apps/{appId}/deploys/{deployId}/abort", h.Abort)
	return r
}

func postCanary(r chi.Router, action, ifMatch string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, canaryDeployPath+action, nil)
	if ifMatch != "" {
		req.Header.Set("If-Match", ifMatch)
	}
	req = req.WithContext(auth.SetUser(req.Context(), &domain.User{ID: "dev-1", Active: true}))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func TestCanaryHandler_PromoteNeedsTheAppVersionAndAuditsIt(t *testing.T) {
	f, audit := &fakeCanaries{}, &recordingAudit{}
	router := canaryRouterWith(f, audit)
	if rec := postCanary(router, "promote", ""); rec.Code != http.StatusPreconditionRequired || f.promoted != 0 {
		t.Fatalf("no If-Match: %d (%d calls), want 428 and no promote", rec.Code, f.promoted)
	}
	rec := postCanary(router, "promote", "7")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("promote: %d %s", rec.Code, rec.Body)
	}
	if f.got != [3]string{deployHandlerProject, "app-1", "dep-9"} || f.version != 7 {
		t.Errorf("promoted %v at %d", f.got, f.version)
	}
	if len(audit.entries) != 1 || audit.entries[0].Action != "app.canary_promote" || audit.entries[0].UserID != "dev-1" {
		t.Errorf("audit %+v", audit.entries)
	}
}

func TestCanaryHandler_AbortNeedsNoVersionAndAuditsIt(t *testing.T) {
	f, audit := &fakeCanaries{}, &recordingAudit{}
	rec := postCanary(canaryRouterWith(f, audit), "abort", "")
	if rec.Code != http.StatusOK || f.aborted != 1 {
		t.Fatalf("abort: %d %s", rec.Code, rec.Body)
	}
	if len(audit.entries) != 1 || audit.entries[0].Action != "app.canary_abort" {
		t.Errorf("audit %+v", audit.entries)
	}
}

func TestCanaryHandler_MapsRefusals(t *testing.T) {
	cases := []struct {
		err  error
		want int
	}{
		{service.ErrCanaryOff, http.StatusNotFound},
		{apphost.ErrDeployNotFound, http.StatusNotFound},
		{apphost.ErrAppVersionConflict, http.StatusPreconditionFailed},
		{service.ErrCanaryNotRunning, http.StatusConflict},
		{apphost.ErrAppBusy, http.StatusConflict},
		{service.ErrAppCapacity, http.StatusServiceUnavailable},
		{errors.New("boom"), http.StatusInternalServerError},
	}
	for _, tc := range cases {
		audit := &recordingAudit{}
		rec := postCanary(canaryRouterWith(&fakeCanaries{err: tc.err}, audit), "promote", "3")
		if rec.Code != tc.want {
			t.Errorf("%v: %d, want %d", tc.err, rec.Code, tc.want)
		}
		if len(audit.entries) != 0 {
			t.Errorf("%v: a refused promote was audited", tc.err)
		}
	}
}

func TestCanaryHandler_RefusesABadDeployID(t *testing.T) {
	f := &fakeCanaries{}
	req := httptest.NewRequest(http.MethodPost, "/api/projects/"+deployHandlerProject+"/apps/app-1/deploys/a%20b/abort", nil)
	rec := httptest.NewRecorder()
	canaryRouterWith(f, nil).ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || f.aborted != 0 {
		t.Errorf("%d, %d calls", rec.Code, f.aborted)
	}
}

func TestCanaryHandler_AWaitedPromoteAnswersHowItEnded(t *testing.T) {
	promoting := &apphost.Deploy{ID: "dep-9", Status: apphost.DeployStatusCanary, Spec: apphost.DeploySpec{Report: &apphost.DeployReport{
		Strategy: &apphost.StrategyReport{Phase: apphost.PhasePromoting, PromoteAt: &time.Time{}}}}}
	back := &apphost.Deploy{ID: "dep-9", Status: apphost.DeployStatusCanary, Spec: apphost.DeploySpec{Report: &apphost.DeployReport{
		Strategy: &apphost.StrategyReport{Phase: apphost.PhaseCanary, PromoteError: "no room"}}}}
	for name, tc := range map[string]struct {
		query string
		reads []*apphost.Deploy
		want  int
		body  string
	}{
		"promoted":        {"wait=true", []*apphost.Deploy{promoting, {ID: "dep-9", Status: apphost.DeployStatusSucceeded}}, http.StatusOK, "succeeded"},
		"aborted":         {"wait=true", []*apphost.Deploy{{ID: "dep-9", Status: apphost.DeployStatusAborted}}, http.StatusConflict, "aborted"},
		"did not finish":  {"wait=true", []*apphost.Deploy{promoting, back}, http.StatusUnprocessableEntity, "no room"},
		"still promoting": {"wait=true&timeout=1", []*apphost.Deploy{promoting}, http.StatusGatewayTimeout, "carries on"},
		"not a wait":      {"wait=maybe", nil, http.StatusBadRequest, "wait"},
	} {
		t.Run(name, func(t *testing.T) {
			f := &fakeCanaries{reads: tc.reads}
			rec := postCanary(canaryRouterWith(f, nil), "promote?"+tc.query, "7")
			if rec.Code != tc.want || !strings.Contains(rec.Body.String(), tc.body) {
				t.Errorf("%d %s, want %d with %q", rec.Code, rec.Body, tc.want, tc.body)
			}
			if tc.want == http.StatusBadRequest && f.promoted != 0 {
				t.Error("a request that could not be read promoted")
			}
		})
	}
}
