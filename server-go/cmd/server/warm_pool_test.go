package main

import (
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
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

func TestWarmPool_FlagOffBuildsNothing(t *testing.T) {
	parts, err := buildWarmPool(warmPoolConfig("k8s"), nil, nil)
	if err != nil || parts != nil {
		t.Fatalf("built %+v, %v with the flag off", parts, err)
	}
}

func TestWarmPool_RefusesTheBootWithoutALeaseStoreOrAKubernetesClient(t *testing.T) {
	on := warmPoolConfig("k8s", features.ServerlessWarmPool)
	kube := k8s.NewClientFromInterfaces(fake.NewClientset(), nil)
	if _, err := buildWarmPool(on, nil, kube); !errors.Is(err, errWarmPoolNeeds) {
		t.Errorf("no lease store: %v", err)
	}
	var leases storage.WarmDiskLeaseStore = (*pgstore.Store)(nil)
	if _, err := buildWarmPool(on, leases, nil); !errors.Is(err, errWarmPoolNeeds) {
		t.Errorf("no Kubernetes client: %v", err)
	}
}

func TestWarmPool_BuildsTheFenceAndTheLocalAttacherWhenOn(t *testing.T) {
	kube := k8s.NewClientFromInterfaces(fake.NewClientset(), nil)
	parts, err := buildWarmPool(warmPoolConfig("k8s", features.ServerlessWarmPool), (*pgstore.Store)(nil), kube)
	if err != nil || parts == nil || parts.fence == nil || parts.attacher == nil || parts.hibernation == nil {
		t.Fatalf("parts %+v, %v", parts, err)
	}
}

// gatedPostgres is the Postgres provisioner as the wiring sees it.
type gatedPostgres struct {
	provisioner.DatabaseProvisioner
	gate provisioner.WarmPoolGate
}

func (g *gatedPostgres) SupportedType() domain.DatabaseType { return domain.PostgreSQL }

func (g *gatedPostgres) SetWarmPoolGate(gate provisioner.WarmPoolGate) { g.gate = gate }

// With the flag off nothing is wired, so pause and resume run exactly as before.
// On, hibernation of a pooled database goes through the pool's lease (review of PR 1001).
func TestWarmPool_WiringGatesHibernationOnlyWhenOn(t *testing.T) {
	off := &gatedPostgres{}
	wireWarmPool(warmPoolConfig("k8s"), nil, nil, provisioner.NewFactory(off))
	if off.gate != nil {
		t.Fatal("the flag is off, yet hibernation is gated")
	}
	on := &gatedPostgres{}
	kube := k8s.NewClientFromInterfaces(fake.NewClientset(), nil)
	wireWarmPool(warmPoolConfig("k8s", features.ServerlessWarmPool), (*pgstore.Store)(nil), kube, provisioner.NewFactory(on))
	if on.gate == nil {
		t.Fatal("the flag is on, yet pause and resume bypass the pool's lease")
	}
}

func TestWarmPool_GatingRefusesAFactoryWithoutAGateablePostgres(t *testing.T) {
	if err := gateHibernation(provisioner.NewFactory(), nil); err == nil {
		t.Fatal("no Postgres provisioner to gate was accepted")
	}
}
