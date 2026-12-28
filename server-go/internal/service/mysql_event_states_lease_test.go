package service

import (
	"context"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-1378: the first look and a plan change at the same moment.

// lookBeforePlanWrite plays the minute's pass while a plan change is between reading the row and writing it whole.
type lookBeforePlanWrite struct {
	*storage.FileSystemStore
	look func()
}

func (s *lookBeforePlanWrite) UpdateIfStatus(inst *domain.DatabaseInstance, expected string) error {
	if look := s.look; look != nil && inst.Tier == domain.Standard {
		s.look = nil
		look()
	}
	return s.FileSystemStore.UpdateIfStatus(inst, expected)
}

func TestAPlanChangeDuringTheFirstLookDoesNotLoseTheEvents(t *testing.T) {
	svc, store, mock := setupMySQLTest(t)
	inst := provisionMySQL(t, svc, store, "")
	key := inst.Namespace + "/" + k8s.MySQLClusterName(inst.Infra)
	restored, err := k8s.WithMySQLRestore(mock.CRDs[key], k8s.MySQLRestoreSource{Namespace: inst.Namespace, ProjectID: inst.ProjectID,
		Point: at(6, 0), CredentialsSecret: "creds"}, k8s.MySQLBackupOpts{Disk: "5Gi", Plan: config.TierConfig{CPU: "0.5", Memory: "1Gi"},
		Store: k8s.MySQLBackupStore{Bucket: "backups", Endpoint: testR2Endpoint}})
	if err != nil {
		t.Fatal(err)
	}
	set(t, restored, "2026-12-29T06:10:00Z", "status", "restoredTime")
	if err := unstructured.SetNestedField(restored.Object, int64(0), "status", "currentPrimaryIndex"); err != nil {
		t.Fatal(err)
	}
	mock.CRDs[key] = restored
	adapter := NewMySQLBackupAdapter(MySQLBackupAdapterConfig{Kube: mock})
	adapter.instances = store
	adapter.SetOperationClaimer(svc)
	adapter.SetPodStreamer(offEvents("app.nightly"))
	named := func() int {
		row, err := store.FindByProjectID(inst.ProjectID)
		if err != nil {
			t.Fatal(err)
		}
		return len(EventsToCheck(row.RollbackLog, at(12, 0)))
	}
	look := func() {
		row, _ := store.FindByProjectID(inst.ProjectID)
		if err := adapter.lookAtRestoredEvents(context.Background(), row); err != nil {
			t.Fatal(err)
		}
	}
	wrapped := &lookBeforePlanWrite{FileSystemStore: store}
	wrapped.look = look
	svc.store = wrapped
	setOrgTier(svc, "org1", domain.Standard)
	if err := svc.ApplyOrgTier(context.Background(), inst.ProjectID, domain.Standard, AcceptRestart); err != nil {
		t.Fatal(err)
	}
	if wrapped.look != nil {
		t.Fatal("the look never ran")
	}
	look()
	if got := named(); got != 1 || k8s.EventsPending(mock.CRDs[key]) {
		t.Errorf("one minute later %d events are named, still marked %v", got, k8s.EventsPending(mock.CRDs[key]))
	}
}
