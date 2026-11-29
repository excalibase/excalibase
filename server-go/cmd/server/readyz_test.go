package main

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"github.com/excalibase/provisioning-poc/internal/readiness"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

type alwaysUp struct{}

func (alwaysUp) PingContext(context.Context) error { return nil }

func readyzStatus(t *testing.T, ready *readiness.Checker) (int, string) {
	t.Helper()
	instances := fakestore.NewInstances()
	platform := &fakePlatform{Orgs: fakestore.NewOrgs(), Tokens: fakestore.NewTokens()}
	deps := policyDeps(t, instances, platform, edgefn.NewFunctionStore(t.TempDir()))
	deps.ready = ready
	cfg := config.AppConfig{DeploymentMode: "cloud", Port: "24005", PublicPort: "24006"}
	public, internal := newListeners(cfg, buildRouter(cfg, platform, instances, deps))
	for _, server := range []*http.Server{public, internal} {
		rec := httptest.NewRecorder()
		server.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
		if server == internal {
			return rec.Code, rec.Body.String()
		}
	}
	return 0, ""
}

func TestReadyz_IsMountedAndAnswersFromTheChecker(t *testing.T) {
	ready := readiness.New(alwaysUp{}, nil, readiness.Options{})
	if code, body := readyzStatus(t, ready); code != http.StatusOK || body != "ok" {
		t.Fatalf("/readyz = %d %q, want 200 ok", code, body)
	}
	ready.Drain()
	if code, body := readyzStatus(t, ready); code != http.StatusServiceUnavailable || body != "draining" {
		t.Fatalf("/readyz after drain = %d %q, want 503 draining", code, body)
	}
}

func TestReadyz_FailsClosedWithoutAChecker(t *testing.T) {
	if code, _ := readyzStatus(t, nil); code != http.StatusServiceUnavailable {
		t.Fatalf("/readyz with no checker = %d, want 503: an unwired probe must not say ready", code)
	}
}

func TestReadinessOptions_ManualUnsealKeepsASealedPodReady(t *testing.T) {
	manual := config.AppConfig{VaultUnseal: config.VaultUnseal{Provider: config.UnsealProviderManual}}
	if !readinessOptions(manual).SealedIsReady {
		t.Error("manual unseal goes through the Service; a sealed pod must stay ready")
	}
	for _, provider := range []string{config.UnsealProviderAWSKMS, config.UnsealProviderPlaintext, ""} {
		auto := config.AppConfig{VaultUnseal: config.VaultUnseal{Provider: provider}}
		if readinessOptions(auto).SealedIsReady {
			t.Errorf("provider %q unseals itself; a sealed pod is not ready", provider)
		}
	}
}

type storeWithProbe struct {
	storage.PlatformStore
	probe *sql.DB
}

func (s storeWithProbe) ProbeDB() *sql.DB { return s.probe }

func TestProbeConnection_PrefersTheStoresOwnProbeConnection(t *testing.T) {
	probe := &sql.DB{}
	if got := probeConnection(storeWithProbe{probe: probe}); got != readiness.Pinger(probe) {
		t.Fatal("readiness must ping the probe connection, not the request pool")
	}
}
