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

// EXC-946: a second database needs its own namespace and a lifecycle for it (PR 3). Until that exists the
// flag must not be settable, so no install can half-build a second database.
func TestBootRefusesMultiDatabaseUntilItsNamespaceLifecycleExists(t *testing.T) {
	on := []features.Feature{features.MultiDatabase}
	for _, mode := range []string{"k8s", "docker"} {
		err := bootPolicyError(config.AppConfig{ProvisionerMode: mode, DarkFeatures: on}, nil)
		if err == nil || !strings.Contains(err.Error(), "FEATURE_MULTI_DATABASE") {
			t.Errorf("%s: the boot went on with FEATURE_MULTI_DATABASE on: %v", mode, err)
		}
		if err := bootPolicyError(config.AppConfig{ProvisionerMode: mode}, nil); err != nil {
			t.Errorf("%s: refused with the flag off: %v", mode, err)
		}
	}
}
