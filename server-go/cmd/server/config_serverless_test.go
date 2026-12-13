package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/features"
)

func serverlessConfigAnswer(t *testing.T, mode string, flags features.Flags, ingress string) bool {
	t.Helper()
	t.Setenv("SERVERLESS_WAKER_INGRESS", ingress)
	w := httptest.NewRecorder()
	serveConfig(config.AppConfig{ProvisionerMode: mode}, flags)(w, httptest.NewRequest(http.MethodGet, "/api/config", nil))
	var body struct {
		Serverless bool `json:"serverless"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	return body.Serverless
}

// Studio offers the choice only where a database that sleeps can be woken: the control for that is the
// server's own answer, not the feature flag.
func TestConfigSaysServerlessIsOfferedOnlyWithAReachableWaker(t *testing.T) {
	on := features.NewStatic(features.ServerlessWarmPool)
	if !serverlessConfigAnswer(t, "k8s", on, "cilium") {
		t.Fatal("not offered with the pool on and a waker clients reach")
	}
	for name, offered := range map[string]bool{
		"flag on, no way in":   serverlessConfigAnswer(t, "k8s", on, ""),
		"flag off":             serverlessConfigAnswer(t, "k8s", features.NewStatic(), "cilium"),
		"single host":          serverlessConfigAnswer(t, "docker", on, "cilium"),
		"a range list, no CNI": serverlessConfigAnswer(t, "k8s", on, "cidrs"),
	} {
		if offered {
			t.Errorf("%s: offered", name)
		}
	}
}
