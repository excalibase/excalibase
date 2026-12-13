package waker

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/wakerapi"
)

func controlPlaneAt(t *testing.T, serve http.HandlerFunc) *HTTPControlPlane {
	t.Helper()
	server := httptest.NewServer(serve)
	t.Cleanup(server.Close)
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return NewHTTPControlPlane(server.URL+"/", tokenFile, server.Client())
}

func TestHTTPControlPlane_SendsTheTokenAndReadsTheRoutes(t *testing.T) {
	plane := controlPlaneAt(t, func(w http.ResponseWriter, r *http.Request) {
		var asked wakerapi.RoutesRequest
		_ = json.NewDecoder(r.Body).Decode(&asked)
		if r.URL.Path != wakerapi.RoutesPath || r.Header.Get("Authorization") != "Bearer tok" || len(asked.Listening) != 1 || asked.Listening[0] != 30001 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(wakerapi.RoutesResponse{Ports: []int{30001, 30002}})
	})
	ports, err := plane.Routes(context.Background(), []int{30001})
	if err != nil || len(ports) != 2 {
		t.Fatalf("ports %v, %v", ports, err)
	}
}

func TestHTTPControlPlane_ReadsEachWakeAnswer(t *testing.T) {
	for _, tc := range []struct {
		status  int
		body    wakerapi.WakeResponse
		address string
		err     error
	}{
		{http.StatusOK, wakerapi.WakeResponse{Address: "10.42.1.5:5432"}, "10.42.1.5:5432", nil},
		{http.StatusServiceUnavailable, wakerapi.WakeResponse{Error: "wait"}, "", ErrWait},
		{http.StatusNotFound, wakerapi.WakeResponse{}, "", ErrGone},
	} {
		plane := controlPlaneAt(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.status)
			_ = json.NewEncoder(w).Encode(tc.body)
		})
		address, err := plane.Wake(context.Background(), 30001)
		if address != tc.address || !errors.Is(err, tc.err) {
			t.Fatalf("%d: %q, %v", tc.status, address, err)
		}
	}
	for _, status := range []int{http.StatusBadGateway, http.StatusUnauthorized} {
		plane := controlPlaneAt(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(status) })
		if _, err := plane.Wake(context.Background(), 30001); err == nil || errors.Is(err, ErrWait) || errors.Is(err, ErrGone) {
			t.Fatalf("%d: %v", status, err)
		}
	}
	empty := controlPlaneAt(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{}`)) })
	if _, err := empty.Wake(context.Background(), 30001); err == nil {
		t.Fatal("an answer without an address was taken")
	}
}
