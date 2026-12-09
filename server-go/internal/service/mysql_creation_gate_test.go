package service

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-902: where MySQL is not installed, a new MySQL project is refused even
// though its provisioner is registered to look after existing ones.
func TestCreatesRefusesMySQLOnceClosed(t *testing.T) {
	store, _ := storage.NewFileSystemStore(t.TempDir())
	mock := k8s.NewMockClient()
	factory := provisioner.NewFactory(provisioner.NewPostgreSQLProvisioner(mock, ""), provisioner.NewMySQLProvisioner(mock))
	svc := NewProvisioningService(store, factory, mock)
	if !svc.creates(domain.MySQL) {
		t.Fatal("MySQL creation is closed by default")
	}
	svc.CloseMySQLCreation()
	if svc.creates(domain.MySQL) {
		t.Error("MySQL creation is open after it was closed")
	}
	if !svc.creates(domain.PostgreSQL) {
		t.Error("closing MySQL creation closed Postgres")
	}
}
