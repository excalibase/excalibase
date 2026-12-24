package service

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// EXC-1223: CloudNativePG's retention removes backups on its own, and does not
// know that a project stopped by a restore still needs the copy its row names.

// retentionOf reads a store's retention policy.
func retentionOf(mock *k8s.MockClient, key string) string {
	policy, _, _ := unstructured.NestedString(mock.CRDs[key].Object, "spec", "retentionPolicy")
	return policy
}

type retentionLab struct {
	svc       *BackupService
	mock      *k8s.MockClient
	store     *storeWithStatus
	own, next string
}

// storeWithStatus is one Kubernetes project whose row the test moves.
type storeWithStatus struct {
	t    *testing.T
	lab  *retentionLab
	inst *domain.DatabaseInstance
}

func newRetentionLab(t *testing.T) *retentionLab {
	t.Helper()
	inst := backedUpSource()
	mock := k8s.NewMockClient()
	lab := &retentionLab{mock: mock}
	own := k8s.BackupObjectStoreName(domain.NewInfraNames(inst.ProjectID))
	lab.own, lab.next = inst.Namespace+"/"+own, inst.Namespace+"/"+own+"-pg18"
	for _, key := range []string{lab.own, lab.next, inst.Namespace + "/other-backups"} {
		store, err := k8s.BuildBackupObjectStore(inst.ProjectID, inst.Namespace, k8s.ObjectStoreOpts{Bucket: "b", SecretName: "s"}, 7)
		if err != nil {
			t.Fatal(err)
		}
		store.SetName(key[len(inst.Namespace)+1:])
		mock.CRDs[key] = store
	}
	instances := emptyInstanceStore(t)
	if err := instances.Create(inst); err != nil {
		t.Fatal(err)
	}
	adapter := NewK8sBackupAdapter(mock, StaticBackupStorage(r2Storage()))
	lab.svc = NewBackupServiceWithAdapters(instances, map[domain.DeploymentMode]BackupAdapter{domain.ModeK8s: adapter}, "")
	lab.store = &storeWithStatus{t: t, lab: lab, inst: inst}
	return lab
}

func (s *storeWithStatus) pass(status domain.ProvisioningStage, reason string) BackupRetentionReport {
	s.t.Helper()
	row, err := s.lab.svc.store.FindByProjectID(s.inst.ProjectID)
	if err != nil {
		s.t.Fatal(err)
	}
	row.Status, row.FailureReason, row.CurrentStep = string(status), reason, ""
	if status == domain.StatusRestoring {
		row.CurrentStep = domain.RestoreStepRestoreStopped
	}
	if err := s.lab.svc.store.Update(row); err != nil {
		s.t.Fatal(err)
	}
	return s.lab.svc.PurgeExpiredBackups(context.Background())
}

func (l *retentionLab) wantRetention(t *testing.T, want string) {
	t.Helper()
	for _, key := range []string{l.own, l.next} {
		if got := retentionOf(l.mock, key); got != want {
			t.Fatalf("%s keeps %q, want %q", key, got, want)
		}
	}
	if got := retentionOf(l.mock, l.store.inst.Namespace+"/other-backups"); got != "7d" {
		t.Fatalf("another store was changed to %q", got)
	}
}

var namedCopy = fmt.Sprintf(RestoreNotPutBackFormat, "safety-1")

func TestAStoppedProjectsBackupsAreKeptUntilARestoreSucceeds(t *testing.T) {
	lab := newRetentionLab(t)
	lab.store.pass(domain.StatusRestoring, namedCopy)
	lab.wantRetention(t, "")
	// A second pass must not lose what it holds.
	lab.store.pass(domain.StatusRestoring, namedCopy)
	lab.store.pass(domain.StatusActive, "")
	lab.wantRetention(t, "7d")
}

// A cancelled deletion leaves a stopped project paused, and resuming it is no restore.
func TestBackupsStayKeptWhileTheRowStillNamesACopy(t *testing.T) {
	lab := newRetentionLab(t)
	lab.store.pass(domain.StatusRestoring, namedCopy)
	for _, status := range []domain.ProvisioningStage{"PAUSED", domain.StatusActive} {
		lab.store.pass(status, namedCopy)
		lab.wantRetention(t, "")
	}
}

func TestAHealthyProjectsStoreIsNotWritten(t *testing.T) {
	lab := newRetentionLab(t)
	report := lab.store.pass(domain.StatusActive, "")
	lab.wantRetention(t, "7d")
	for _, call := range lab.mock.Calls {
		if len(call) > 9 && call[:9] == "UpdateCRD" {
			t.Fatalf("wrote %s", call)
		}
	}
	if len(report.Failed) != 0 {
		t.Fatalf("report %+v", report)
	}
}

func TestAHoldThatCannotBeWrittenIsReported(t *testing.T) {
	lab := newRetentionLab(t)
	lab.mock.UpdateCRDError = errors.New("apiserver away")
	report := lab.store.pass(domain.StatusRestoring, namedCopy)
	if len(report.Failed) != 1 || report.Failed[0] != lab.store.inst.ProjectID {
		t.Fatalf("report %+v", report)
	}
}

// Only a project back in service gives its retention back.
func TestOnlyAProjectInServiceIsReleased(t *testing.T) {
	lab := newRetentionLab(t)
	lab.store.pass(domain.StatusRestoring, namedCopy)
	lab.store.pass("PAUSED", "")
	lab.wantRetention(t, "")
}
