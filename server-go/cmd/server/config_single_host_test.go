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
