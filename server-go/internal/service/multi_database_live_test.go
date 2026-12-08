//go:build live

package service

import (
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
)

// EXC-946 PR 5: more than one database per project on a real cluster, through the service the API calls: a second
// database is built in a namespace of its own beside the first, both answer, the first (the project's own namespace,
// where its apps run) cannot be deleted while the second stands, and deleting the second leaves the first.
//
//	go test ./internal/service/ -tags=live -run TestLiveMultiDatabaseFlow -v -count=1 -timeout 45m
func TestLiveMultiDatabaseFlow(t *testing.T) {
	lab := startFailureLab(t)
	lab.svc.SetTierStore(replicaFlowTiers{})
	lab.svc.SetFeatures(features.NewStatic(features.MultiDatabase))

	firstID, firstNamespace := lab.activeProject(t, "multidb")
	container, err := lab.store.ProjectForDatabase(lab.ctx, firstID)
	if err != nil || container == nil {
		t.Fatalf("the first database has no project (%v)", err)
	}
	added, err := lab.svc.AddContainerDatabase(lab.ctx, container.ID, "", domain.ProvisioningRequest{ProjectName: "ledger", DBType: domain.PostgreSQL, PostgresVersion: "17"})
	if err != nil {
		t.Fatalf("add the second database: %v", err)
	}
	second := lab.row(t, added.ProjectID)
	if second == nil || second.Status != string(domain.StatusActive) {
		logRollback(t, second)
		t.Fatalf("the second database is not ACTIVE: %+v", second)
	}
	if second.Namespace == firstNamespace {
		t.Errorf("the second database shares the first's namespace %s: it must have one of its own", firstNamespace)
	}
	t.Run("both databases answer", func(t *testing.T) {
		lab.clusterAnswers(t, firstID, firstNamespace)
		lab.clusterAnswers(t, second.ProjectID, second.Namespace)
	})
	t.Run("a second database needs a name of its own, and a taken one is refused", func(t *testing.T) {
		if _, err := lab.svc.AddContainerDatabase(lab.ctx, container.ID, "", domain.ProvisioningRequest{DBType: domain.PostgreSQL, PostgresVersion: "17"}); !errors.Is(err, ErrDatabaseNameRequired) {
			t.Errorf("no name: %v, want ErrDatabaseNameRequired", err)
		}
		if _, err := lab.svc.AddContainerDatabase(lab.ctx, container.ID, "", domain.ProvisioningRequest{ProjectName: "LEDGER", DBType: domain.PostgreSQL, PostgresVersion: "17"}); !errors.Is(err, ErrDatabaseNameTaken) {
			t.Errorf("a taken name: %v, want ErrDatabaseNameTaken", err)
		}
	})
	t.Run("the first database goes last", func(t *testing.T) {
		if err := lab.svc.SetDeletionProtection(firstID, false); err != nil {
			t.Fatalf("turn protection off: %v", err)
		}
		if err := lab.svc.Deprovision(lab.ctx, firstID); !errors.Is(err, ErrDatabaseHoldsProjectApps) {
			t.Fatalf("deleting the first database while the second stands: %v, want ErrDatabaseHoldsProjectApps", err)
		}
	})
	t.Run("deleting the second leaves the first", func(t *testing.T) {
		lab.removeProject(t, second.ProjectID)
		lab.waitNsGone(t, second.Namespace)
		lab.clusterAnswers(t, firstID, firstNamespace)
	})
	lab.removeProject(t, firstID)
}
