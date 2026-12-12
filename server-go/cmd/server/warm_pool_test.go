package main

import (
	"errors"
	"testing"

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
	if err != nil || parts == nil || parts.fence == nil || parts.attacher == nil {
		t.Fatalf("parts %+v, %v", parts, err)
	}
}

func TestWarmPool_WiringIsQuietOffAndBuildsOn(t *testing.T) {
	wireWarmPool(warmPoolConfig("k8s"), nil, nil)
	kube := k8s.NewClientFromInterfaces(fake.NewClientset(), nil)
	wireWarmPool(warmPoolConfig("k8s", features.ServerlessWarmPool), (*pgstore.Store)(nil), kube)
}
