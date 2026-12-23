package main

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/email"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// idleSweepStore is the platform store as far as the idle sweep needs it.
type idleSweepStore struct {
	storage.PlatformStore
	asked chan string
}

func (s *idleSweepStore) LeaderLock(int64) storage.LeaderLock { return alwaysLeads{} }

func (s *idleSweepStore) ListProjectActivity(context.Context) (map[string]domain.ProjectActivity, error) {
	return nil, nil
}

func (s *idleSweepStore) DatabaseWork(_ context.Context, projectID string) (int64, bool, error) {
	select {
	case s.asked <- projectID:
	default:
	}
	return 0, false, context.Canceled
}

type alwaysLeads struct{}

func (alwaysLeads) Acquire(context.Context) (storage.LeaderLease, bool, error) {
	return sweepLease{}, true, nil
}

type sweepLease struct{}

func (sweepLease) Valid(context.Context) bool    { return true }
func (sweepLease) Release(context.Context) error { return nil }

// EXC-1170: the sweep the server starts judges a Postgres project by its
// database too.
func TestTheIdleSweepAsksAPostgresProjectsDatabase(t *testing.T) {
	store, err := storage.NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Create(&domain.DatabaseInstance{
		ProjectID: "pg1", OrgID: "o", Tier: domain.Free, Status: "ACTIVE", DBType: domain.PostgreSQL,
		DeploymentMode: domain.ModeK8s, CreatedAt: &domain.FlexTime{Time: time.Now().Add(-time.Hour)},
	}); err != nil {
		t.Fatal(err)
	}
	kube := k8s.NewMockClient()
	provSvc := service.NewProvisioningService(store, provisioner.NewFactory(), kube)
	platform := &idleSweepStore{asked: make(chan string, 1)}
	stop := startIdlePauseScheduler(config.AppConfig{AutoPauseEnabled: true, AutoPauseInterval: 10 * time.Millisecond},
		platform, store, provSvc, service.NewPauseService(service.PauseServiceConfig{Instances: store}), email.NewNoopSender(), nil)
	defer stop()
	select {
	case projectID := <-platform.asked:
		if projectID != "pg1" {
			t.Fatalf("asked for %s", projectID)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the sweep never looked for the project's client work")
	}
}
