package service

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// olderArchivingProject archives to the platform store with the upload setting of an earlier release.
func (lab *renewalLab) olderArchivingProject(t *testing.T, id, status string) string {
	t.Helper()
	lab.archivingProject(t, id, status)
	secret := lab.mock.Secrets["org-"+id+"/"+k8s.BackupCredentialsSecretName]
	secret[k8s.BackupCredentialsBucketKey] = []byte(platformStore().Bucket)
	secret[k8s.BackupCredentialsEndpointKey] = []byte(platformStore().Endpoint)
	key := "org-" + id + "/" + k8s.BackupObjectStoreName(domain.NewInfraNames(id))
	if err := unstructured.SetNestedField(lab.mock.CRDs[key].Object, int64(2), "spec", "configuration", "wal", "maxParallel"); err != nil {
		t.Fatal(err)
	}
	return key
}

func (lab *renewalLab) parallelUploads(key string) int64 {
	n, _, _ := unstructured.NestedInt64(lab.mock.CRDs[key].Object, "spec", "configuration", "wal", "maxParallel")
	return n
}

func TestRenewalPassRaisesTheUploadSettingOfExistingStores(t *testing.T) {
	lab := newRenewalLab(t)
	active := lab.olderArchivingProject(t, "active", "ACTIVE")
	paused := lab.olderArchivingProject(t, "paused", string(domain.StatusPaused))

	report := lab.renewer.RenewDue(context.Background())
	if len(report.Failed) != 0 {
		t.Fatalf("failures: %v", report.Failed)
	}
	for _, key := range []string{active, paused} {
		if got := lab.parallelUploads(key); got != 8 {
			t.Errorf("%s: maxParallel = %d, want 8", key, got)
		}
	}
	before := len(lab.mock.Calls)
	lab.renewer.RenewDue(context.Background())
	if slices.Contains(lab.mock.Calls[before:], "UpdateCRD:"+active) {
		t.Error("a store already at the setting was written again")
	}
}

func TestRenewalPassRaisesTheSettingWhileTheCredentialIsFresh(t *testing.T) {
	lab := newRenewalLab(t)
	key := lab.olderArchivingProject(t, "fresh", "ACTIVE")
	secret := lab.mock.Secrets["org-fresh/"+k8s.BackupCredentialsSecretName]
	secret[k8s.BackupCredentialsExpiresAtKey] = []byte(lab.now.Add(11 * time.Hour).Format(time.RFC3339))

	if report := lab.renewer.RenewDue(context.Background()); report.Renewed != 0 {
		t.Fatalf("report %+v, want no renewal", report)
	}
	if got := lab.parallelUploads(key); got != 8 {
		t.Errorf("maxParallel = %d, want 8", got)
	}
}

func TestAnUploadSettingThatCannotBeWrittenDoesNotFailTheRenewal(t *testing.T) {
	lab := newRenewalLab(t)
	key := lab.olderArchivingProject(t, "p", "ACTIVE")
	lab.mock.UpdateCRDError = errors.New("api server away")

	report := lab.renewer.RenewDue(context.Background())
	if len(report.Failed) != 0 || report.Renewed != 1 {
		t.Fatalf("report %+v, want the credential renewed and no failure", report)
	}
	if got := lab.parallelUploads(key); got != 2 {
		t.Errorf("maxParallel = %d, want the store as it was", got)
	}
}
