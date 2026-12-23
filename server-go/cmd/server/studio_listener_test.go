package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/clientaddr"
	"github.com/excalibase/provisioning-poc/internal/config"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
)

// EXC-1121: on an install with no public Studio address, Studio's own proxy reaches provisioning. Whatever
// address that pod forwards is not believed: limits, bans and the audit log see the pod itself.
func TestStudioListenerDoesNotBelieveTheForwardedAddress(t *testing.T) {
	edge, err := clientaddr.ParseTrustedProxies("10.42.0.0/16")
	if err != nil {
		t.Fatal(err)
	}
	seen := []string{}
	internalOnly := false
	router := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, clientaddr.FromRequest(r))
		internalOnly = custommw.IsInternalListener(r)
	})
	cfg := config.AppConfig{Port: "24005", PublicPort: "24006", StudioPort: "24007", TrustedProxyCIDRs: edge}
	studio := newStudioListener(cfg, router)
	if studio == nil || studio.Addr != ":24007" {
		t.Fatalf("studio listener = %+v, want :24007", studio)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/auth/login", nil)
	req.RemoteAddr = "10.42.0.9:40000"
	req.Header.Set("X-Forwarded-For", "203.0.113.5")
	studio.Handler.ServeHTTP(httptest.NewRecorder(), req)
	if len(seen) != 1 || seen[0] != "10.42.0.9" {
		t.Errorf("client address = %v, want the Studio pod's own", seen)
	}
	// Not the internal listener either: Studio is a browser's way in, never a way to in-cluster routes.
	if internalOnly {
		t.Error("Studio's listener is marked internal, which opens in-cluster routes to a browser")
	}
}

func TestNoStudioListenerWithoutItsPort(t *testing.T) {
	if studio := newStudioListener(config.AppConfig{Port: "24005", PublicPort: "24006"}, http.NotFoundHandler()); studio != nil {
		t.Fatalf("listening on %s without STUDIO_PORT", studio.Addr)
	}
}

func TestStudioPortMustBeItsOwnPort(t *testing.T) {
	edge, err := clientaddr.ParseTrustedProxies("10.42.0.0/16")
	if err != nil {
		t.Fatal(err)
	}
	for port, ok := range map[string]bool{"": true, "24007": true, "24005": false, "24006": false, "x": false, "70000": false} {
		cfg := config.AppConfig{Port: "24005", PublicPort: "24006", StudioPort: port, TrustedProxyCIDRs: edge}
		if err := cfg.CheckPublicListener(); (err == nil) != ok {
			t.Errorf("STUDIO_PORT=%q: err = %v", port, err)
		}
	}
}

func TestTheStudioListenerIsOpenedWithTheOthers(t *testing.T) {
	public, inner := &http.Server{}, &http.Server{}
	if got := withStudioListener(config.AppConfig{}, http.NotFoundHandler(), public, inner); len(got) != 2 {
		t.Errorf("%d listeners without STUDIO_PORT", len(got))
	}
	if got := withStudioListener(config.AppConfig{StudioPort: "24007"}, http.NotFoundHandler(), public, inner); len(got) != 3 {
		t.Errorf("%d listeners with STUDIO_PORT", len(got))
	}
}

// Signed in through a port-forward, a change from that address is Studio's own; from anywhere else it is not.
func TestOnlyALoopbackStudioOriginCanBeNamed(t *testing.T) {
	edge, err := clientaddr.ParseTrustedProxies("10.42.0.0/16")
	if err != nil {
		t.Fatal(err)
	}
	for origin, ok := range map[string]bool{"http://localhost:8080": true, "http://127.0.0.1:8080": true,
		"http://evil.example:8080": false, "http://localhost.evil.example:80": false, "https://localhost:8080/x": false} {
		cfg := config.AppConfig{Port: "24005", PublicPort: "24006", StudioPort: "24007", StudioLocalOrigin: origin, TrustedProxyCIDRs: edge}
		if err := cfg.CheckPublicListener(); (err == nil) != ok {
			t.Errorf("%s: %v", origin, err)
		}
	}
	if err := (config.AppConfig{Port: "24005", PublicPort: "24006", StudioLocalOrigin: "http://localhost:8080", TrustedProxyCIDRs: edge}).CheckPublicListener(); err == nil {
		t.Error("an origin was accepted with no Studio listener")
	}
}
