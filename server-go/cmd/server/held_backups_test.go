package main

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// heldStore is a platform store that records held backups and finds the container of a database.
type heldStore struct{ *poolStore }

func (heldStore) SettleHeldServiceBackups(context.Context, string, string) (bool, error) {
	return false, nil
}
func (heldStore) BeginHeldServiceBackup(context.Context, storage.HeldServiceBackupStart) error {
	return nil
}
func (heldStore) FinishHeldServiceBackup(context.Context, string, int64) error { return nil }
func (heldStore) FailHeldServiceBackup(context.Context, string, string) error  { return nil }
func (heldStore) ProjectForDatabase(context.Context, string) (*domain.Project, error) {
	return nil, storage.ErrContainerNotFound
}

func TestTheHeldBackupWriterNeedsAStoreThatRecordsThem(t *testing.T) {
	backups := service.StaticBackupStorage(&domain.S3Credentials{Bucket: "bk"})
	flags := features.NewStatic(features.HeldBackupWriter)
	if heldBackupWriterOf(heldStore{newPoolStore(t)}, backups, flags) == nil {
		t.Fatal("a store that records held backups gets a writer")
	}
	if heldBackupWriterOf(newPoolStore(t), backups, flags) != nil {
		t.Fatal("a store that cannot record them gets none")
	}
}

type noApps struct{ apphost.Store }

func TestHeldAppDisksAreWiredOnlyForAStoreThatRecordsHeldBackups(t *testing.T) {
	prov := &service.ProvisioningService{}
	flags := features.NewStatic(features.HeldBackupWriter)
	if !wireHeldAppDisks(heldStore{newPoolStore(t)}, prov, noApps{}, heldAppDiskSources{}, flags) {
		t.Fatal("a store that records held backups gets the app disk writer")
	}
	if wireHeldAppDisks(newPoolStore(t), prov, noApps{}, heldAppDiskSources{}, flags) {
		t.Fatal("a store that cannot record them gets none")
	}
	if wireHeldAppDisks(heldStore{newPoolStore(t)}, prov, nil, heldAppDiskSources{}, flags) {
		t.Fatal("without the apps there is nothing to hold")
	}
}

// The writer is built in the handler wiring, beside the single host teardown that removes the disks it reads.
func TestTheHandlerWiringHoldsAppDisksBeforeTheProjectIsRemoved(t *testing.T) {
	main, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	teardown, err := os.ReadFile("project_workload_stop.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(main), "wireAppTeardown(a, appDeploySvc)") || !strings.Contains(string(teardown), "wireHeldAppDisks(a.sqlStore, a.provSvc,") {
		t.Error("an app's disk would be removed with no held backup")
	}
}

type noClusters struct{}

func (noClusters) GetCRD(context.Context, schema.GroupVersionResource, string, string) (*unstructured.Unstructured, error) {
	return nil, errors.New("no cluster")
}

type noWake struct{}

func (noWake) Wake(context.Context, *unstructured.Unstructured) error { return nil }

func TestTheHeldBackupWakerNeedsItsParts(t *testing.T) {
	if err := wireHeldBackupWaker(nil, nil, noWake{}); err == nil {
		t.Error("no clusters accepted")
	}
	if err := wireHeldBackupWaker(nil, noClusters{}, nil); err == nil {
		t.Error("no waker accepted")
	}
	if err := wireHeldBackupWaker(&service.ProvisioningService{}, noClusters{}, noWake{}); err != nil {
		t.Errorf("no held backup writer is not an error, there is nothing to wake for: %v", err)
	}
}

// The warm pool is built after the held backup writer, so the pool's wiring is where the writer gets its waker.
func TestTheWarmPoolWiringGivesTheHeldBackupWriterItsWaker(t *testing.T) {
	body, err := os.ReadFile("warm_pool.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "wireHeldBackupWaker(provSvc, kube, parts.hibernation)") {
		t.Error("a database asleep would fail its held backup: nothing wakes it")
	}
}
