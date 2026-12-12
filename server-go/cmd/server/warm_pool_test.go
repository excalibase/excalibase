package main

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/warmpool"
	"k8s.io/client-go/kubernetes/fake"
)

func warmPoolConfig(mode string, on ...features.Feature) config.AppConfig {
	return config.AppConfig{ProvisionerMode: mode, DarkFeatures: on}
}

func TestWarmPool_WantedOnlyOnKubernetesWithItsFlag(t *testing.T) {
	cases := map[string]struct {
		cfg  config.AppConfig
		want bool
	}{
		"flag on, k8s":         {warmPoolConfig("k8s", features.ServerlessWarmPool), true},
		"flag off, k8s":        {warmPoolConfig("k8s"), false},
		"flag on, single host": {warmPoolConfig("docker", features.ServerlessWarmPool), false},
	}
	for name, tc := range cases {
		if got := warmPoolWanted(tc.cfg); got != tc.want {
			t.Errorf("%s: wanted = %v, want %v", name, got, tc.want)
		}
	}
}

type standingLeader struct{}

func (standingLeader) IsLeader(context.Context) (bool, error) { return false, nil }

func TestWarmPool_FlagOffBuildsNothing(t *testing.T) {
	parts, err := buildWarmPool(warmPoolConfig("k8s"), nil, nil, nil)
	if err != nil || parts != nil {
		t.Fatalf("built %+v, %v with the flag off", parts, err)
	}
	off := &gatedPostgres{}
	if pool := wireWarmPool(warmPoolConfig("k8s"), nil, nil, provisioner.NewFactory(off)); pool != nil {
		t.Fatal("wired a pool with the flag off")
	}
	if off.gate != nil {
		t.Fatal("the flag is off, yet hibernation is gated")
	}
}

func TestWarmPool_RefusesTheBootWithoutAStoreAClientOrALeader(t *testing.T) {
	on := warmPoolConfig("k8s", features.ServerlessWarmPool)
	kube := k8s.NewClientFromInterfaces(fake.NewClientset(), nil)
	if _, err := buildWarmPool(on, nil, kube, standingLeader{}); !errors.Is(err, errWarmPoolNeeds) {
		t.Errorf("no store: %v", err)
	}
	if _, err := buildWarmPool(on, (*pgstore.Store)(nil), nil, standingLeader{}); !errors.Is(err, errWarmPoolNeeds) {
		t.Errorf("no Kubernetes client: %v", err)
	}
	if _, err := buildWarmPool(on, (*pgstore.Store)(nil), kube, nil); !errors.Is(err, errWarmPoolNeeds) {
		t.Errorf("no leader: %v", err)
	}
}

func TestWarmPool_BuildsThePoolAndItsLoopWhenOn(t *testing.T) {
	kube := k8s.NewClientFromInterfaces(fake.NewClientset(), nil)
	parts, err := buildWarmPool(warmPoolConfig("k8s", features.ServerlessWarmPool), (*pgstore.Store)(nil), kube, standingLeader{})
	if err != nil || parts == nil || parts.fence == nil || parts.attacher == nil || parts.pool == nil || parts.loop == nil || parts.hibernation == nil {
		t.Fatalf("parts %+v, %v", parts, err)
	}
}

// The platform store keeps leases, projects and audit, so the boot's assertion holds.
var _ warmPoolStore = (*pgstore.Store)(nil)

// gatedPostgres is the Postgres provisioner as the wiring sees it.
type gatedPostgres struct {
	provisioner.DatabaseProvisioner
	gate provisioner.WarmPoolGate
}

func (g *gatedPostgres) SupportedType() domain.DatabaseType { return domain.PostgreSQL }

func (g *gatedPostgres) SetWarmPoolGate(gate provisioner.WarmPoolGate) { g.gate = gate }

func TestWarmPool_GatingRefusesAFactoryWithoutAGateablePostgres(t *testing.T) {
	if err := gateHibernation(provisioner.NewFactory(), nil); err == nil {
		t.Fatal("no Postgres provisioner to gate was accepted")
	}
	gated := &gatedPostgres{}
	if err := gateHibernation(provisioner.NewFactory(gated), &warmpool.Hibernation{}); err != nil || gated.gate == nil {
		t.Fatalf("a gateable Postgres was not gated: %v", err)
	}
}
