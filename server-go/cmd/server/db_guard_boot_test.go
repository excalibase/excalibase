package main

import (
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/features"
)

func TestBootRefusesBlockedAddressesOnADatapathThatReadsThemAsAnAllowList(t *testing.T) {
	on := []features.Feature{features.DBGuard}
	if err := bootPolicyError(config.AppConfig{ProvisionerMode: "k8s", DarkFeatures: on}, nil); err == nil {
		t.Error("the boot went on with the flag on and no Cilium datapath")
	}
	if err := bootPolicyError(config.AppConfig{ProvisionerMode: "k8s", DarkFeatures: on, DBEdgeDatapath: "cilium"}, nil); err != nil {
		t.Errorf("refused a Cilium datapath: %v", err)
	}
}

func TestBootRefusesIPv6AddressesWithoutTheirRangeAndDNSToken(t *testing.T) {
	on := []features.Feature{features.DBIPv6}
	if err := bootPolicyError(config.AppConfig{ProvisionerMode: "k8s", DarkFeatures: on}, nil); err == nil {
		t.Error("the boot went on with FEATURE_DBIPV6 and no IPv6 configuration")
	}
	if err := bootPolicyError(config.AppConfig{ProvisionerMode: "k8s"}, nil); err != nil {
		t.Errorf("refused with the flag off: %v", err)
	}
}

// EXC-946: on Kubernetes a second database has its own namespace, fenced to its project's apps, so the flag
// may be on. A single host has no per-database network yet (PR 4), so there it is still refused.
func TestBootRefusesMultiDatabaseOnlyOnASingleHost(t *testing.T) {
	on := []features.Feature{features.MultiDatabase}
	if err := bootPolicyError(config.AppConfig{ProvisionerMode: "k8s", DarkFeatures: on}, nil); err != nil {
		t.Errorf("k8s: FEATURE_MULTI_DATABASE was refused: %v", err)
	}
	err := bootPolicyError(config.AppConfig{ProvisionerMode: "docker", DarkFeatures: on}, nil)
	if err == nil || !strings.Contains(err.Error(), "FEATURE_MULTI_DATABASE") {
		t.Errorf("docker: the boot went on with FEATURE_MULTI_DATABASE on: %v", err)
	}
	for _, mode := range []string{"k8s", "docker"} {
		if err := bootPolicyError(config.AppConfig{ProvisionerMode: mode}, nil); err != nil {
			t.Errorf("%s: refused with the flag off: %v", mode, err)
		}
	}
}
