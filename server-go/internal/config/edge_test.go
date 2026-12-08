package config

import (
	"maps"
	"net/netip"
	"slices"
	"strings"
	"testing"
)

func TestLoadEdge(t *testing.T) {
	t.Setenv("EDGE_NAMESPACE", "haproxy-controller")
	t.Setenv("EDGE_POD_LABELS", "app.kubernetes.io/name=kubernetes-ingress")
	t.Setenv("EDGE_POD_PORTS", "8080, 8443")
	cfg := Load()
	if cfg.EdgeNamespace != "haproxy-controller" {
		t.Errorf("EdgeNamespace = %q", cfg.EdgeNamespace)
	}
	if !maps.Equal(cfg.EdgePodLabels, map[string]string{"app.kubernetes.io/name": "kubernetes-ingress"}) {
		t.Errorf("EdgePodLabels = %v", cfg.EdgePodLabels)
	}
	if !slices.Equal(cfg.EdgePodPorts, []int{8080, 8443}) {
		t.Errorf("EdgePodPorts = %v", cfg.EdgePodPorts)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("a complete edge must pass: %v", err)
	}
}

func TestParseEdgePodPorts(t *testing.T) {
	if got, err := parseEdgePodPorts(" "); err != nil || got != nil {
		t.Errorf("empty: got %v, %v", got, err)
	}
	for _, raw := range []string{"http", "0", "65536", "-1", "8080,8080", "8080,,8443", "80-90"} {
		if _, err := parseEdgePodPorts(raw); err == nil {
			t.Errorf("%q must be refused", raw)
		}
	}
}

func edgeConfig() AppConfig {
	return AppConfig{AppTmpPercent: 25,
		ProvisionerMode: "k8s", DeploymentMode: "cloud",
		EdgeNamespace: "haproxy-controller", EdgePodLabels: map[string]string{"app.kubernetes.io/name": "kubernetes-ingress"},
		EdgePodPorts: []int{8080, 8443},
	}
}

// The edge is all three settings or none: a namespace alone would open every pod in it.
func TestValidateEdgeIsAllOrNothing(t *testing.T) {
	if err := (AppConfig{AppTmpPercent: 25, ProvisionerMode: "k8s", DeploymentMode: "cloud"}).Validate(); err != nil {
		t.Fatalf("no edge at all must pass: %v", err)
	}
	cases := map[string]struct {
		mutate func(*AppConfig)
		want   string
	}{
		"ports without namespace": {func(c *AppConfig) { c.EdgeNamespace = "" }, "EDGE_NAMESPACE"},
		"bad namespace":           {func(c *AppConfig) { c.EdgeNamespace = "Not_A_Namespace" }, "EDGE_NAMESPACE"},
		"no pod labels":           {func(c *AppConfig) { c.EdgePodLabels = nil }, "EDGE_POD_LABELS"},
		"namespace without ports": {func(c *AppConfig) { c.EdgePodPorts = nil }, "EDGE_POD_PORTS"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			cfg := edgeConfig()
			tc.mutate(&cfg)
			err := cfg.Validate()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want an error naming %s, got %v", tc.want, err)
			}
		})
	}
}

func TestLoadEdgeOnNodes(t *testing.T) {
	t.Setenv("EDGE_NAMESPACE", "haproxy-controller")
	t.Setenv("EDGE_POD_LABELS", "app.kubernetes.io/name=kubernetes-ingress")
	t.Setenv("EDGE_POD_PORTS", "8080,8443")
	if cfg := Load(); cfg.EdgeNodes.Enabled || len(cfg.EdgeNodes.Addresses) != 0 {
		t.Errorf("unset must open no node, got %+v", cfg.EdgeNodes)
	}
	t.Setenv("EDGE_ON_NODES", "true")
	t.Setenv("EDGE_NODE_ADDRESSES", "203.0.113.7, 2001:db8::7")
	cfg := Load()
	want := []netip.Addr{netip.MustParseAddr("203.0.113.7"), netip.MustParseAddr("2001:db8::7")}
	if !cfg.EdgeNodes.Enabled || !slices.Equal(cfg.EdgeNodes.Addresses, want) {
		t.Errorf("EdgeNodes = %+v", cfg.EdgeNodes)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("an edge on named nodes must pass: %v", err)
	}
}

func TestParseEdgeNodes(t *testing.T) {
	for _, raw := range []string{"yes", "off", "2", "443"} {
		if _, err := parseEdgeNodes(raw, ""); err == nil {
			t.Errorf("EDGE_ON_NODES %q must be refused", raw)
		}
	}
	for _, raw := range []string{"node-1", "203.0.113.0/24", "0.0.0.0", "::", "127.0.0.1", "169.254.169.254", "224.0.0.1", "fe80::1%eth0", "203.0.113.7,", "203.0.113.7,203.0.113.7"} {
		if _, err := parseEdgeNodes("true", raw); err == nil {
			t.Errorf("EDGE_NODE_ADDRESSES %q must be refused", raw)
		}
	}
}

func TestValidateEdgeNodes(t *testing.T) {
	cases := map[string]struct {
		mutate func(*AppConfig)
		want   string
	}{
		"on nodes with no edge": {func(c *AppConfig) {
			*c = AppConfig{AppTmpPercent: 25, ProvisionerMode: "k8s", DeploymentMode: "cloud", EdgeNodes: EdgeNodes{Enabled: true}}
		}, "EDGE_NAMESPACE"},
		"addresses with no nodes": {func(c *AppConfig) {
			c.EdgeNodes = EdgeNodes{Addresses: []netip.Addr{netip.MustParseAddr("203.0.113.7")}}
		}, "EDGE_ON_NODES"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			cfg := edgeConfig()
			tc.mutate(&cfg)
			if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want an error naming %s, got %v", tc.want, err)
			}
		})
	}
}
