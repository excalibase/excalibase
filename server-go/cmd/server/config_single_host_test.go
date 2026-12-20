package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/features"
)

// EXC-952: Studio learns a single host from the server's own mode, not from an opt-in metrics flag.
func TestServeConfig_SaysWhetherThisIsASingleHost(t *testing.T) {
	for mode, want := range map[string]bool{"docker": true, "kubernetes": false, "": false} {
		w := httptest.NewRecorder()
		serveConfig(config.AppConfig{ProvisionerMode: mode}, features.NewStatic())(w, httptest.NewRequest(http.MethodGet, "/api/config", nil))
		var body struct {
			SingleHost bool `json:"singleHost"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if body.SingleHost != want {
			t.Errorf("mode %q: singleHost = %v, want %v", mode, body.SingleHost, want)
		}
	}
}

// EXC-965: Studio learns whether this install offers functions, so a single host without a runtime says so up front.
func TestServeConfig_SaysWhetherFunctionsAreOffered(t *testing.T) {
	cases := map[string]struct {
		cfg  config.AppConfig
		want bool
	}{
		"kubernetes":                 {config.AppConfig{ProvisionerMode: "kubernetes"}, true},
		"single host, no runtime":    {config.AppConfig{ProvisionerMode: "docker"}, false},
		"single host with a runtime": {config.AppConfig{ProvisionerMode: "docker", DenoRuntimeURLEnv: "http://deno-runtime:8000"}, true},
	}
	for name, tc := range cases {
		w := httptest.NewRecorder()
		serveConfig(tc.cfg, features.NewStatic())(w, httptest.NewRequest(http.MethodGet, "/api/config", nil))
		var body struct {
			Functions bool `json:"functions"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if body.Functions != tc.want {
			t.Errorf("%s: functions = %v, want %v", name, body.Functions, tc.want)
		}
	}
}

// EXC-1035: Studio learns whether file storage is mounted, so it does not ask a route that answers 404.
func TestServeConfig_SaysWhetherFileStorageIsOffered(t *testing.T) {
	complete := config.FileStorageConfig{AccessKeyID: "id", SecretAccessKey: "key", Endpoint: "http://s3:9000", Bucket: "files"}
	for name, tc := range map[string]struct {
		files config.FileStorageConfig
		want  bool
	}{"configured": {complete, true}, "not configured": {config.FileStorageConfig{}, false}} {
		w := httptest.NewRecorder()
		serveConfig(config.AppConfig{FileStorage: tc.files}, features.NewStatic())(w, httptest.NewRequest(http.MethodGet, "/api/config", nil))
		var body struct {
			Storage *bool `json:"storage"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if body.Storage == nil || *body.Storage != tc.want {
			t.Errorf("%s: storage = %v, want %v", name, body.Storage, tc.want)
		}
	}
}
