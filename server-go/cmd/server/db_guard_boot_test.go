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

// EXC-946: on Kubernetes a second database has its own namespace, fenced to its project's apps; on a single
// host it sits on the shared tenant bridge like any database and joins only its own project's network. The
// flag may be on with either.
func TestBootTakesMultiDatabaseOnEveryHost(t *testing.T) {
	on := []features.Feature{features.MultiDatabase}
	for _, mode := range []string{"k8s", "docker"} {
		if err := bootPolicyError(config.AppConfig{ProvisionerMode: mode, DarkFeatures: on}, nil); err != nil {
			t.Errorf("%s: FEATURE_MULTI_DATABASE was refused: %v", mode, err)
		}
	}
}
