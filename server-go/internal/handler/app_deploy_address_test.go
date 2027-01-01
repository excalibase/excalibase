package handler

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/service"
)

// fakeAddress answers the app's own hostname's certificate.
type fakeAddress struct {
	view *service.HostCertificateView
	err  error
	asks int
}

func (f *fakeAddress) HostCertificate(_ context.Context, projectID, appID string) (*service.HostCertificateView, error) {
	f.asks++
	if projectID != deployHandlerProject || appID != "app-1" {
		return nil, errors.New("asked about another app")
	}
	return f.view, f.err
}

func newDeployRouter(h *AppDeployHandler) chi.Router {
	r := chi.NewRouter()
	r.Post("/api/projects/{projectId}/apps/{appId}/deploy", h.Deploy)
	r.Get("/api/projects/{projectId}/apps/{appId}/deploys/{deployId}", h.GetDeploy)
	return r
}

func addressRouter(t *testing.T, address AppAddressState) (*fakeAppDeployer, func(status string) map[string]any) {
	t.Helper()
	deployer := ciDeployer()
	h := NewAppDeployHandler(deployer)
	h.SetDeployWait(time.Minute)
	h.waitPoll = time.Millisecond
	h.SetAddressState(address)
	return deployer, func(status string) map[string]any {
		statusesThen(deployer, status)
		r := newDeployRouter(h)
		rec := ciDeployRequest(t, r, http.MethodPost, waitDeployPath+"?wait=true", ciBody, ciToken)
		return deployBody(t, rec)
	}
}

func TestDeployWait_SaysWhetherTheAddressIsReady(t *testing.T) {
	cases := []struct {
		status string
		ready  bool
	}{
		{apphost.DomainIssuing, false},
		{apphost.DomainActive, true},
		{apphost.DomainIssueFailed, false},
		{service.HostCertificateNone, false},
	}
	for _, c := range cases {
		t.Run(c.status, func(t *testing.T) {
			_, answer := addressRouter(t, &fakeAddress{view: &service.HostCertificateView{Status: c.status, FailureReason: "x"}})
			body := answer(apphost.DeployStatusSucceeded)
			if body["addressReady"] != c.ready {
				t.Fatalf("addressReady = %v, want %v: %v", body["addressReady"], c.ready, body)
			}
			cert, _ := body["certificate"].(map[string]any)
			if cert["status"] != c.status {
				t.Fatalf("certificate = %v, want status %s", body["certificate"], c.status)
			}
		})
	}
}

// A certificate the platform cannot read must not fail a deploy that is live.
func TestDeployWait_AnUnreadableCertificateLeavesTheDeployAnswerAlone(t *testing.T) {
	_, answer := addressRouter(t, &fakeAddress{err: errors.New("api down")})
	body := answer(apphost.DeployStatusSucceeded)
	if body["status"] != "succeeded" {
		t.Fatalf("body = %v", body)
	}
	if _, has := body["addressReady"]; has {
		t.Fatalf("an unknown state must be left out, not reported as not ready: %v", body)
	}
}

// A deploy that did not go live has no address to wait for.
func TestDeployWait_AFailedDeployDoesNotAskAboutTheAddress(t *testing.T) {
	fake := &fakeAddress{view: &service.HostCertificateView{Status: apphost.DomainActive}}
	_, answer := addressRouter(t, fake)
	body := answer(apphost.DeployStatusFailed)
	if _, has := body["addressReady"]; has || fake.asks != 0 {
		t.Fatalf("asked %d times, body %v", fake.asks, body)
	}
}

// Without custom-domain certificates wired (no issuer) the answer is as before.
func TestDeployWait_WithoutAnIssuerTheAnswerHasNoAddressFields(t *testing.T) {
	deployer := ciDeployer()
	statusesThen(deployer, apphost.DeployStatusSucceeded)
	h := NewAppDeployHandler(deployer)
	h.SetDeployWait(time.Minute)
	h.waitPoll = time.Millisecond
	body := deployBody(t, ciDeployRequest(t, newDeployRouter(h), http.MethodPost, waitDeployPath+"?wait=true", ciBody, ciToken))
	if _, has := body["addressReady"]; has {
		t.Fatalf("body = %v", body)
	}
}

// CI whose wait ended (202) polls the deploy; the poll carries the same answer.
func TestGetDeploy_CarriesTheAddressState(t *testing.T) {
	deployer := ciDeployer()
	statusesThen(deployer, apphost.DeployStatusSucceeded)
	h := NewAppDeployHandler(deployer)
	h.SetAddressState(&fakeAddress{view: &service.HostCertificateView{Status: apphost.DomainIssuing}})
	rec := ciDeployRequest(t, newDeployRouter(h), http.MethodGet, waitDeployPath+"s/dep-1", "", ciToken)
	body := deployBody(t, rec)
	if body["addressReady"] != false {
		t.Fatalf("body = %v", body)
	}
}
