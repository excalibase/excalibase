package main

import (
	"context"
	"errors"
	"net/netip"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/dbguard"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

func autoBanConfig(mode string, on ...features.Feature) config.AppConfig {
	return config.AppConfig{ProvisionerMode: mode, DarkFeatures: on, LokiURL: "http://loki"}
}

func TestAutoBan_WantedOnlyOnKubernetesWithBothFlagsAndABanStore(t *testing.T) {
	both := []features.Feature{features.DBGuard, features.DBGuardAuto}
	cases := map[string]struct {
		cfg   config.AppConfig
		store storage.PlatformStore
		want  bool
	}{
		"both flags, k8s, bans store": {autoBanConfig("k8s", both...), bansCapableStore{}, true},
		"auto flag off":               {autoBanConfig("k8s", features.DBGuard), bansCapableStore{}, false},
		"guard flag off":              {autoBanConfig("k8s", features.DBGuardAuto), bansCapableStore{}, false},
		"no flag":                     {autoBanConfig("k8s"), bansCapableStore{}, false},
		"single host":                 {autoBanConfig("docker", both...), bansCapableStore{}, false},
		"no store":                    {autoBanConfig("k8s", both...), nil, false},
		"no Loki to read":             {config.AppConfig{ProvisionerMode: "k8s", DarkFeatures: both}, bansCapableStore{}, false},
	}
	for name, tc := range cases {
		if got := autoBanWanted(tc.cfg, tc.store); got != tc.want {
			t.Errorf("%s: wanted = %v, want %v", name, got, tc.want)
		}
	}
}

func TestAutoBan_StartsNothingWhenNotWanted(t *testing.T) {
	stop := startAutoBan(autoBanConfig("k8s"), bansCapableStore{}, nil, nil)
	if stop == nil {
		t.Fatal("a stop function always comes back")
	}
	stop()
}

func TestBootRefusesTheAutomaticDetectorWithoutWhatItNeeds(t *testing.T) {
	on := []features.Feature{features.DBGuardAuto}
	if err := bootPolicyError(config.AppConfig{ProvisionerMode: "k8s", DarkFeatures: on, DBEdgeDatapath: "cilium"}, nil); err == nil {
		t.Error("the boot went on with the detector on and the blocked-address flag off")
	}
}

type nodeLister struct{ k8s.KubeClient }

func (nodeLister) NodeAddresses(context.Context) ([]netip.Addr, error) { return nil, nil }

func TestAutoBan_RefusesToRunWithoutItsAuditHistoryAndNodes(t *testing.T) {
	// bansCapableStore has no audit log and no ban history; a mock client lists no nodes.
	if _, _, _, err := autoBanCollaborators(bansCapableStore{}, nodeLister{}); !errors.Is(err, errAutoBanNeeds) {
		t.Errorf("a store that cannot audit: err = %v", err)
	}
	if _, _, _, err := autoBanCollaborators(bansCapableStore{}, k8s.NewMockClient()); !errors.Is(err, errAutoBanNeeds) {
		t.Errorf("a client that cannot list nodes: err = %v", err)
	}
}

type auditingStore struct {
	bansCapableStore
	dbguard.Auditor
	dbguard.History
}

func TestAutoBan_RunsWithAllThree(t *testing.T) {
	if _, _, _, err := autoBanCollaborators(auditingStore{}, nodeLister{}); err != nil {
		t.Fatalf("err = %v", err)
	}
}
