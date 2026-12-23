package main

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// restoreStore is a platform store that reads held backups, finds containers and databases, and audits.
type restoreStore struct{ *poolStore }

func (restoreStore) ListRetainedServiceBackups(context.Context, string) ([]storage.RetainedServiceBackup, error) {
	return nil, nil
}

func (restoreStore) GetRetainedServiceBackup(context.Context, string, string) (*storage.RetainedServiceBackup, error) {
	return nil, storage.ErrRetainedBackupNotFound
}

func (restoreStore) FindProject(context.Context, string) (*domain.Project, error) {
	return nil, storage.ErrContainerNotFound
}

func (restoreStore) FindByProjectID(string) (*domain.DatabaseInstance, error) { return nil, nil }

func (restoreStore) LogAudit(context.Context, *domain.AuditEntry) error { return nil }

const heldTestOrigin = "https://api.example.test"

// The restorer needs a store that reads, finds and audits, and the provisioning service that adds the database.
func TestTheHeldBackupRestorerNeedsAStoreAndProvisioning(t *testing.T) {
	provisioning := &service.ProvisioningService{}
	if heldBackupRestorerOf(restoreStore{newPoolStore(t)}, provisioning, k8s.NewMockClient(), nil, heldTestOrigin) == nil {
		t.Fatal("a store that reads held backups, with provisioning, gets a restorer")
	}
	if heldBackupRestorerOf(restoreStore{newPoolStore(t)}, nil, k8s.NewMockClient(), nil, heldTestOrigin) != nil {
		t.Fatal("without provisioning nothing can be added, so there is no restorer")
	}
	if heldBackupRestorerOf(newPoolStore(t), provisioning, k8s.NewMockClient(), nil, heldTestOrigin) != nil {
		t.Fatal("a store that cannot read held backups gets none")
	}
}

// The handler reads on any store that holds backups, and restores only where the restorer exists.
func TestTheHeldBackupsHandlerRestoresOnlyWhereARestorerExists(t *testing.T) {
	if newRetainedBackupsHandler(newPoolStore(t), nil, nil, nil, heldTestOrigin) != nil {
		t.Fatal("a store that holds no held backups gets no handler")
	}
	if newRetainedBackupsHandler(restoreStore{newPoolStore(t)}, &service.ProvisioningService{}, k8s.NewMockClient(), nil, heldTestOrigin) == nil {
		t.Fatal("the list is served")
	}
	if newRetainedBackupsHandler(restoreStore{newPoolStore(t)}, nil, nil, nil, heldTestOrigin) == nil {
		t.Fatal("the list is served without a restorer")
	}
}
