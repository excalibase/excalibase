package config

import (
	"context"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/features"
)

func TestParseDBEdgeDatapath(t *testing.T) {
	for raw, want := range map[string]string{"": "", "cilium": "cilium", " Cilium ": "cilium"} {
		got, err := parseDBEdgeDatapath(raw)
		if err != nil || got != want {
			t.Errorf("%q: got %q, %v; want %q", raw, got, err, want)
		}
	}
	for _, raw := range []string{"kube-proxy", "calico", "cilium,calico"} {
		if _, err := parseDBEdgeDatapath(raw); err == nil {
			t.Errorf("%q was accepted", raw)
		}
	}
}

func TestLoadReadsTheDatapath(t *testing.T) {
	t.Setenv("CORS_ORIGINS", "https://app.test")
	t.Setenv(EnvDBEdgeDatapath, DBEdgeDatapathCilium)
	if got := Load().DBEdgeDatapath; got != "cilium" {
		t.Fatalf("DBEdgeDatapath = %q", got)
	}
}

func TestDBGuardRefusesToStartWithoutACiliumDatapath(t *testing.T) {
	on := []features.Feature{features.DBGuard}
	tests := map[string]struct {
		cfg     AppConfig
		wantErr bool
	}{
		"flag on, kube-proxy":         {AppConfig{ProvisionerMode: "k8s", DarkFeatures: on}, true},
		"flag on, cilium":             {AppConfig{ProvisionerMode: "k8s", DarkFeatures: on, DBEdgeDatapath: "cilium"}, false},
		"flag off, kube-proxy":        {AppConfig{ProvisionerMode: "k8s"}, false},
		"flag on, single host":        {AppConfig{ProvisionerMode: "docker", DarkFeatures: on}, false},
		"flag off, cilium configured": {AppConfig{ProvisionerMode: "k8s", DBEdgeDatapath: "cilium"}, false},
	}
	for name, tc := range tests {
		err := tc.cfg.CheckDBGuard()
		if (err != nil) != tc.wantErr {
			t.Errorf("%s: err = %v, want error %v", name, err, tc.wantErr)
		}
		if err != nil && !strings.Contains(err.Error(), "DB_EDGE_DATAPATH") {
			t.Errorf("%s: %v does not name the setting", name, err)
		}
	}
}

func TestDBGuardIsADarkFeature(t *testing.T) {
	if featureEnv[features.DBGuard] != "FEATURE_DBGUARD" {
		t.Fatalf("env = %q", featureEnv[features.DBGuard])
	}
	if (AppConfig{}).Features().Enabled(context.Background(), features.DBGuard) {
		t.Fatal("dbguard is on with nothing set")
	}
}
