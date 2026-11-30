package main

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

func TestMaintenanceUpdates_StartOnlyWhenOnAndOnKubernetes(t *testing.T) {
	on := []features.Feature{features.MaintenanceUpdates}
	cases := []struct {
		name string
		cfg  config.AppConfig
		want bool
	}{
		{"flag off", config.AppConfig{ProvisionerMode: "k8s"}, false},
		{"flag on, kubernetes", config.AppConfig{ProvisionerMode: "k8s", DarkFeatures: on}, true},
		{"flag on, single host", config.AppConfig{ProvisionerMode: "docker", DarkFeatures: on}, false},
	}
	for _, c := range cases {
		if got := maintenanceUpdatesWanted(c.cfg); got != c.want {
			t.Errorf("%s: wanted = %v, want %v", c.name, got, c.want)
		}
	}
}

type backfillStore struct {
	storage.MaintenanceUpdateStore
	calls int
	moved int64
	err   error
}

func (b *backfillStore) BackfillMaintenanceDefault(context.Context) (int64, error) {
	b.calls++
	return b.moved, b.err
}

// The databases an older pod created while the releases overlapped read as opted out;
// switching the flag on moves them once, and a failure is reported, not hidden.
func TestMaintenanceUpdates_FlagOnRunsTheDefaultBackfillOnce(t *testing.T) {
	store := &backfillStore{moved: 3}
	if got := runMaintenanceBackfill(context.Background(), store); got != 3 || store.calls != 1 {
		t.Fatalf("moved %d with %d calls, want 3 and 1", got, store.calls)
	}
	failing := &backfillStore{err: errors.New("db down")}
	if got := runMaintenanceBackfill(context.Background(), failing); got != 0 || failing.calls != 1 {
		t.Fatalf("a failed backfill moved %d with %d calls", got, failing.calls)
	}
}

func TestMaintenanceUpdates_ChoicesAreRecordedWhateverTheFlag(t *testing.T) {
	svc := service.NewProvisioningService(nil, nil, nil)
	if !wireMaintenanceChoices(svc, &backfillStore{}) {
		t.Fatal("a store that can record a choice was not wired")
	}
	if wireMaintenanceChoices(svc, struct{}{}) {
		t.Fatal("wired a store that cannot record a choice")
	}
}

// startStore is every platform store the starter reads, with the updater's own two
// stores and a leader lock that never leads, so no tick ever touches a cluster.
type startStore struct {
	storage.PlatformStore
	storage.MaintenanceUpdateStore
	storage.MajorUpgradeStore
	backfills int
}

func (s *startStore) BackfillMaintenanceDefault(context.Context) (int64, error) {
	s.backfills++
	return 0, nil
}

func (s *startStore) LeaderLock(int64) storage.LeaderLock { return noLeader{} }

type startKube struct{ k8s.KubeClient }

func TestMaintenanceUpdates_StartingWithTheFlagOnRunsTheBackfillOnce(t *testing.T) {
	cases := []struct {
		name     string
		features []features.Feature
		want     int
	}{
		{"flag on", []features.Feature{features.MaintenanceUpdates}, 1},
		{"flag off", nil, 0},
	}
	for _, c := range cases {
		store := &startStore{}
		cfg := config.AppConfig{ProvisionerMode: "k8s", DarkFeatures: c.features}
		svc := service.NewProvisioningService(nil, nil, nil)
		stop := startMaintenanceUpdates(cfg, store, nil, svc, startKube{}, nil)
		stop()
		if store.backfills != c.want {
			t.Errorf("%s: the backfill ran %d times, want %d", c.name, store.backfills, c.want)
		}
	}
}
