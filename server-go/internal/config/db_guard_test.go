package config

import (
	"testing"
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
