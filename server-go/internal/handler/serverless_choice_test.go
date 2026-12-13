package handler

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/warmpool"
)

type serverlessSwitchStub struct{ setErr error }

func (serverlessSwitchStub) CanSleep(*unstructured.Unstructured, string) error      { return nil }
func (serverlessSwitchStub) Wake(context.Context, *unstructured.Unstructured) error { return nil }
func (s serverlessSwitchStub) SetServerless(_ context.Context, _ *unstructured.Unstructured, _ string, _ bool) error {
	return s.setErr
}

func serverlessRouter(f *clusterChangeFixture) chi.Router {
	r := chi.NewRouter()
	h := NewProvisioningHandler(f.svc, &adminOrgStore{})
	r.Put("/api/provision/{projectId}/serverless", h.SetServerless)
	return r
}

func TestSetServerlessIsRefusedWhereDatabasesCannotSleep(t *testing.T) {
	f := newClusterChangeFixture(t)
	w := doRequest(serverlessRouter(f), "PUT", clusterChangeProject+"/serverless", `{"serverless":true}`)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "not available") {
		t.Fatalf("got %d %s", w.Code, w.Body.String())
	}
}

// The control: the same request on a platform that offers it goes through.
func TestSetServerlessAnswersTheSettingsWhenOffered(t *testing.T) {
	f := newClusterChangeFixture(t)
	f.svc.SetServerlessSwitch(serverlessSwitchStub{})
	w := doRequest(serverlessRouter(f), "PUT", clusterChangeProject+"/serverless", `{"serverless":true}`)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"serverlessOffered":true`) {
		t.Fatalf("got %d %s", w.Code, w.Body.String())
	}
}

func TestSetServerlessRefusals(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		setErr     error
		want       int
	}{
		{"no choice", `{}`, nil, 400},
		{"unknown field", `{"serverless":true,"x":1}`, nil, 400},
		{"disk held by a sleep", `{"serverless":true}`, storage.ErrWarmDiskLeased, 409},
		{"asleep", `{"serverless":true}`, warmpool.ErrAsleep, 409},
	} {
		f := newClusterChangeFixture(t)
		f.svc.SetServerlessSwitch(serverlessSwitchStub{setErr: tc.setErr})
		if w := doRequest(serverlessRouter(f), "PUT", clusterChangeProject+"/serverless", tc.body); w.Code != tc.want {
			t.Errorf("%s: got %d %s, want %d", tc.name, w.Code, w.Body.String(), tc.want)
		}
	}
}
