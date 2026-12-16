package main

import (
	"context"
	"errors"
	"net/netip"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/dbguard"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

func autoBanConfig(mode string) config.AppConfig {
	return config.AppConfig{ProvisionerMode: mode, DBEdgeDatapath: config.DBEdgeDatapathCilium, LokiURL: "http://loki"}
}

func TestAutoBan_WantedOnlyOnKubernetesWithCiliumLokiAndABanStore(t *testing.T) {
	cases := map[string]struct {
		cfg   config.AppConfig
		store storage.PlatformStore
		want  bool
	}{
		"cilium, loki, k8s, bans store": {autoBanConfig("k8s"), bansCapableStore{}, true},
		"no cilium datapath":            {config.AppConfig{ProvisionerMode: "k8s", LokiURL: "http://loki"}, bansCapableStore{}, false},
		"single host":                   {autoBanConfig("docker"), bansCapableStore{}, false},
		"no store":                      {autoBanConfig("k8s"), nil, false},
		"no Loki to read":               {config.AppConfig{ProvisionerMode: "k8s", DBEdgeDatapath: config.DBEdgeDatapathCilium}, bansCapableStore{}, false},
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
