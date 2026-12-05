package service

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// namelessAwareInstances lists like the platform store does: a row without
// stored infra names is dropped and reported, the rest are served.
type namelessAwareInstances struct {
	*fakestore.Instances
	reported []string
}

func (s *namelessAwareInstances) Missing(id string) { s.reported = append(s.reported, id) }
func (s *namelessAwareInstances) Present(string)    {}

func (s *namelessAwareInstances) FindAll() ([]*domain.DatabaseInstance, error) {
	rows := make([]*domain.DatabaseInstance, 0, len(s.Items))
	for _, inst := range s.Items {
		rows = append(rows, inst.Clone())
	}
	return storage.ServableInstances(rows, s), nil
}

// A sweep over one database with names and one without serves the first, skips
// and reports the second, and does not panic.
func TestRetentionSweepSkipsAndReportsADatabaseWithoutStoredNames(t *testing.T) {
	lab := newMySQLAdapterLab(t, sourceKeys()...)
	days := 1
	lab.source.BackupRetentionDays = &days
	lab.now = at(7, 0).Add(24 * time.Hour)
	nameless := *lab.source
	nameless.ProjectID, nameless.Infra = "proj-nameless", domain.InfraNames{}
	store := &namelessAwareInstances{Instances: fakestore.NewInstances()}
	store.Items[lab.source.ProjectID] = lab.source
	store.Items[nameless.ProjectID] = &nameless

	svc := NewBackupServiceWithAdapters(store, map[domain.DeploymentMode]BackupAdapter{domain.ModeK8s: &fakeAdapter{}}, "")
	svc.RegisterEngineAdapter(domain.ModeK8s, domain.MySQL, lab.adapter)
	report := svc.PurgeExpiredBackups(context.Background())

	if len(report.Failed) != 0 || len(report.Purged) != 1 || report.Purged[0] != mysqlSourceProject {
		t.Fatalf("report %+v, want only %s purged", report, mysqlSourceProject)
	}
	if len(store.reported) != 1 || store.reported[0] != "proj-nameless" {
		t.Errorf("reported %v, want proj-nameless", store.reported)
	}
}
