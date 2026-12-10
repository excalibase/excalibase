package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/features"
)

// EXC-902: Studio hides the MySQL card from what the server says it creates.
func TestServeConfig_SaysWhetherMySQLIsOffered(t *testing.T) {
	cases := map[string]struct {
		cfg  config.AppConfig
		want bool
	}{
		"kubernetes without the operator": {config.AppConfig{ProvisionerMode: "k8s"}, false},
		"kubernetes with the operator":    {config.AppConfig{ProvisionerMode: "k8s", MySQLEnabled: true}, true},
		"single host":                     {config.AppConfig{ProvisionerMode: "docker"}, true},
	}
	for name, tc := range cases {
		w := httptest.NewRecorder()
		serveConfig(tc.cfg, features.NewStatic())(w, httptest.NewRequest(http.MethodGet, "/api/config", nil))
		var body struct {
			MySQL bool `json:"mysql"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if body.MySQL != tc.want {
			t.Errorf("%s: mysql = %v, want %v", name, body.MySQL, tc.want)
		}
	}
}

// EXC-902: the catalogue answers only where MySQL projects may be created.
func TestRequireMySQLServedHidesTheCatalogueWhereMySQLIsOff(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	for served, want := range map[bool]int{true: http.StatusOK, false: http.StatusNotFound} {
		w := httptest.NewRecorder()
		requireMySQLServed(served)(next).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/mysql/catalog", nil))
		if w.Code != want {
			t.Errorf("served=%v: status %d, want %d", served, w.Code, want)
		}
	}
}

// EXC-902: the provisioning service is closed to new MySQL projects exactly
// where the config says so.
func TestMySQLCreationGateFollowsTheConfig(t *testing.T) {
	if mysqlCreationClosed(config.AppConfig{ProvisionerMode: "k8s"}) != true {
		t.Error("kubernetes without MOCO must close MySQL creation")
	}
	if mysqlCreationClosed(config.AppConfig{ProvisionerMode: "k8s", MySQLEnabled: true}) {
		t.Error("kubernetes with MOCO must allow MySQL creation")
	}
}
