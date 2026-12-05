package main

import (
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
