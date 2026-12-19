package service

import (
	"bytes"
	"context"
	"errors"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const (
	oldTestBucket   = "rustfs-backups"
	oldTestEndpoint = "http://rustfs.excalibase.svc:9000"
	newTestBucket   = "r2-backups"
	newTestEndpoint = "https://account.r2.example"
)

// movedStore is the platform store after the install switched from the
// bundled RustFS to R2.
func movedStore() *domain.S3Credentials {
	moved := platformStore()
	moved.Bucket, moved.Endpoint = newTestBucket, newTestEndpoint
	moved.AccessKeyID, moved.SecretAccessKey = "r2-key", "r2-secret"
	return moved
}

// archivingProject registers a project whose cluster archives to the OLD
// store: its ObjectStore and credential Secret both name it.
func (lab *renewalLab) archivingProject(t *testing.T, id, status string) {
	t.Helper()
	lab.project(t, id, status, lab.now.Add(time.Hour))
	ns := "org-" + id
	secret := lab.mock.Secrets[ns+"/"+k8s.BackupCredentialsSecretName]
	secret[k8s.BackupCredentialsBucketKey] = []byte(oldTestBucket)
	secret[k8s.BackupCredentialsEndpointKey] = []byte(oldTestEndpoint)
	storeName := k8s.BackupObjectStoreName(domain.NewInfraNames(id))
	objectStore, err := k8s.BuildBackupObjectStore(id, ns, k8s.ObjectStoreOpts{
		EndpointURL: oldTestEndpoint, Bucket: oldTestBucket, SecretName: k8s.BackupCredentialsSecretName,
	}, 30)
	if err != nil {
		t.Fatal(err)
	}
	cluster := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "postgresql.cnpg.io/v1", "kind": "Cluster",
		"metadata": map[string]interface{}{"name": domain.NewInfraNames(id).PostgresCluster(), "namespace": ns},
		"spec": map[string]interface{}{"plugins": []interface{}{map[string]interface{}{
			"name": k8s.BarmanCloudPluginName, "isWALArchiver": true,
			"parameters": map[string]interface{}{"barmanObjectName": storeName, "serverName": "cloud"},
		}}},
	}}
	lab.mock.CRDs[ns+"/"+objectStore.GetName()] = objectStore
	lab.mock.CRDs[ns+"/"+cluster.GetName()] = cluster
}

// moveStore switches the platform to the new store with an empty prefix.
func (lab *renewalLab) moveStore(t *testing.T, objects ObjectDeleter) {
	t.Helper()
	lab.renewer.cfg.Storage = StaticBackupStorage(movedStore())
	lab.renewer.cfg.Issuer = newTestIssuer(t, lab.minter, objects)
}

func (lab *renewalLab) objectStoreOf(id string) (destination, endpoint string) {
	obj := lab.mock.CRDs["org-"+id+"/"+k8s.BackupObjectStoreName(domain.NewInfraNames(id))]
	destination, _, _ = unstructured.NestedString(obj.Object, "spec", "configuration", "destinationPath")
	endpoint, _, _ = unstructured.NestedString(obj.Object, "spec", "configuration", "endpointURL")
	return destination, endpoint
}

func (lab *renewalLab) backupsOf(id string) []string {
	var names []string
	for key, obj := range lab.mock.CRDs {
		if obj.GetKind() == "Backup" && strings.HasPrefix(key, "org-"+id+"/") {
			names = append(names, obj.GetName())
		}
	}
	return names
}

func (lab *renewalLab) secretStore(id string) (bucket, endpoint string) {
	secret := lab.mock.Secrets["org-"+id+"/"+k8s.BackupCredentialsSecretName]
	return string(secret[k8s.BackupCredentialsBucketKey]), string(secret[k8s.BackupCredentialsEndpointKey])
}

func captureMoveLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })
	return &buf
}

func TestStoreChangeMovesObjectStoreAndCredentialsToTheNewStore(t *testing.T) {
	lab := newRenewalLab(t)
	lab.archivingProject(t, "a", "ACTIVE")
	logged := captureMoveLog(t)
	lab.moveStore(t, newFakeObjectDeleter())

	report := lab.renewer.RenewDue(context.Background())

	if len(report.Failed) != 0 || report.Renewed != 1 {
		t.Fatalf("report %+v, want the project migrated without failures", report)
	}
	if destination, endpoint := lab.objectStoreOf("a"); destination != "s3://"+newTestBucket+"/a" || endpoint != newTestEndpoint {
		t.Errorf("ObjectStore archives to %q at %q, want the new store", destination, endpoint)
	}
	if bucket, endpoint := lab.secretStore("a"); bucket != newTestBucket || endpoint != newTestEndpoint {
		t.Errorf("credential Secret names bucket %q at %q, want the new store", bucket, endpoint)
	}
	if got := lab.token("a"); got != "token-a/cloud/" {
		t.Errorf("credential token %q was not minted for the project's prefix", got)
	}
	secret := lab.mock.Secrets["org-a/"+k8s.BackupCredentialsSecretName]
	if string(secret[k8s.BackupCredentialsIssuedByKey]) != k8s.BackupKeyFingerprint(movedStore()) {
		t.Errorf("credential derives from %q, want the new platform key", secret[k8s.BackupCredentialsIssuedByKey])
	}
	if got := lab.minter.parents[len(lab.minter.parents)-1]; got.Bucket != newTestBucket || got.AccessKeyID != "r2-key" {
		t.Errorf("minted from parent %+v, want the new store's key", got)
	}
	if backups := lab.backupsOf("a"); len(backups) != 1 || !strings.Contains(backups[0], "-backup-") {
		t.Errorf("first backup on the new store: %v, want exactly one manual-style backup", backups)
	}
	for _, want := range []string{"a", oldTestBucket, newTestBucket, "not deleted"} {
		if !strings.Contains(logged.String(), want) {
			t.Errorf("log %q does not say %q", logged.String(), want)
		}
	}
}

func TestStoreChangeNeverTouchesTheOldBackups(t *testing.T) {
	lab := newRenewalLab(t)
	lab.archivingProject(t, "a", "ACTIVE")
	objects := newFakeObjectDeleter()
	lab.moveStore(t, objects)

	lab.renewer.RenewDue(context.Background())

	if len(objects.deleteCalls) != 0 {
		t.Errorf("object store deletes: %v", objects.deleteCalls)
	}
	if objects.lastBucket != newTestBucket {
		t.Errorf("listed bucket %q, want only the new one", objects.lastBucket)
	}
	for _, call := range lab.mock.Calls {
		if strings.HasPrefix(call, "DeleteCRD:") {
			t.Errorf("a resource was deleted during the move: %s", call)
		}
	}
}

func TestStoreChangeIsRefusedWhenTheNewStoreAlreadyHoldsTheProjectsPrefix(t *testing.T) {
	// The platform went back to a store this project archived to before: its
	// older WAL is there, and archiving over it would mix two histories.
	lab := newRenewalLab(t)
	lab.archivingProject(t, "a", "ACTIVE")
	lab.moveStore(t, newFakeObjectDeleter("a/cloud/wals/0000000100000000/000000010000000000000001.gz"))

	report := lab.renewer.RenewDue(context.Background())

	if len(report.Failed) != 1 || !errors.Is(report.Failed[0], ErrBackupPrefixInUse) {
		t.Fatalf("report %+v, want a refusal naming the used prefix", report)
	}
	if destination, _ := lab.objectStoreOf("a"); destination != "s3://"+oldTestBucket+"/a" {
		t.Errorf("ObjectStore was repointed to %q despite the refusal", destination)
	}
	if bucket, _ := lab.secretStore("a"); bucket != oldTestBucket {
		t.Errorf("credential Secret was rewritten to %q despite the refusal", bucket)
	}
	if backups := lab.backupsOf("a"); len(backups) != 0 {
		t.Errorf("a backup was requested despite the refusal: %v", backups)
	}
}

func TestStoreChangeFailsWithoutChangingAnythingWhenMintingFails(t *testing.T) {
	lab := newRenewalLab(t)
	lab.archivingProject(t, "a", "ACTIVE")
	lab.moveStore(t, newFakeObjectDeleter())
	lab.minter.err = errors.New("r2 is down")

	report := lab.renewer.RenewDue(context.Background())

	if len(report.Failed) != 1 {
		t.Fatalf("report %+v, want one failure", report)
	}
	if destination, _ := lab.objectStoreOf("a"); destination != "s3://"+oldTestBucket+"/a" {
		t.Errorf("ObjectStore repointed to %q without a credential for it", destination)
	}
}

func TestStoreChangeIsRetriedAfterATransientFailureAndNotRepeatedAfterwards(t *testing.T) {
	lab := newRenewalLab(t)
	lab.archivingProject(t, "a", "ACTIVE")
	lab.moveStore(t, newFakeObjectDeleter())

	// The ObjectStore update fails: the Secret, which marks the move as done,
	// must still name the old store so the next pass tries again.
	lab.mock.UpdateCRDError = errors.New("apiserver timeout")
	if report := lab.renewer.RenewDue(context.Background()); len(report.Failed) != 1 {
		t.Fatalf("report %+v, want the failed update reported", report)
	}
	if bucket, _ := lab.secretStore("a"); bucket != oldTestBucket {
		t.Fatalf("Secret names %q after a failed move; a retry would never happen", bucket)
	}

	lab.mock.UpdateCRDError = nil
	if report := lab.renewer.RenewDue(context.Background()); len(report.Failed) != 0 || report.Renewed != 1 {
		t.Fatalf("retry report %+v, want the move completed", report)
	}
	if destination, _ := lab.objectStoreOf("a"); destination != "s3://"+newTestBucket+"/a" {
		t.Errorf("ObjectStore archives to %q after the retry", destination)
	}

	before := len(lab.mock.Calls)
	if report := lab.renewer.RenewDue(context.Background()); report.Renewed != 0 || len(report.Failed) != 0 {
		t.Errorf("third pass %+v, want nothing to do", report)
	}
	for _, call := range lab.mock.Calls[before:] {
		if strings.HasPrefix(call, "ApplyCRD:") || strings.HasPrefix(call, "UpdateCRD:") {
			t.Errorf("a settled project was written again: %s", call)
		}
	}
	if backups := lab.backupsOf("a"); len(backups) != 1 {
		t.Errorf("backups after three passes: %v, want one", backups)
	}
}

func TestStoreChangeStandsWhenTheFirstBackupCannotBeRequested(t *testing.T) {
	// The schedule still takes the first backup on the new store; undoing the
	// move would leave the project archiving nowhere.
	lab := newRenewalLab(t)
	lab.archivingProject(t, "a", "ACTIVE")
	logged := captureMoveLog(t)
	lab.moveStore(t, newFakeObjectDeleter())
	lab.mock.CRDError = errors.New("backup webhook down")

	report := lab.renewer.RenewDue(context.Background())

	if len(report.Failed) != 0 || report.Renewed != 1 {
		t.Fatalf("report %+v, want the move to stand", report)
	}
	if bucket, _ := lab.secretStore("a"); bucket != newTestBucket {
		t.Errorf("Secret names %q, want the new store", bucket)
	}
	if !strings.Contains(logged.String(), "first backup") {
		t.Errorf("log %q does not say the first backup was left to the schedule", logged.String())
	}
}

func TestStoreChangeOfAPausedProjectLeavesTheFirstBackupToItsSchedule(t *testing.T) {
	lab := newRenewalLab(t)
	lab.archivingProject(t, "a", string(domain.StatusPaused))
	lab.moveStore(t, newFakeObjectDeleter())

	report := lab.renewer.RenewDue(context.Background())

	if len(report.Failed) != 0 || report.Renewed != 1 {
		t.Fatalf("report %+v", report)
	}
	if destination, _ := lab.objectStoreOf("a"); destination != "s3://"+newTestBucket+"/a" {
		t.Errorf("a paused project's ObjectStore archives to %q", destination)
	}
	if backups := lab.backupsOf("a"); len(backups) != 0 {
		t.Errorf("a backup was requested from a database that is not running: %v", backups)
	}
}

func TestStoreChangeStillRefusesAMySQLProject(t *testing.T) {
	// MOCO keeps its bucket in its own resources, which this move does not
	// rewrite; renewing against another bucket would fail quietly.
	lab := newRenewalLab(t)
	enabled := true
	if err := lab.store.Create(&domain.DatabaseInstance{
		ProjectID: "my", OrgID: "org", Namespace: "org-my", Status: "ACTIVE",
		DBType: domain.MySQL, DeploymentMode: domain.ModeK8s, BackupEnabled: &enabled,
	}); err != nil {
		t.Fatal(err)
	}
	data, err := k8s.MySQLBackupAccessNameData(&domain.S3Credentials{
		AccessKeyID: "old", SecretAccessKey: "old", SessionToken: "old", ExpiresAt: lab.now.Add(time.Hour),
		IssuedBy: k8s.BackupKeyFingerprint(platformStore()), Bucket: oldTestBucket, Endpoint: oldTestEndpoint,
	})
	if err != nil {
		t.Fatal(err)
	}
	lab.mock.Secrets["org-my/"+k8s.MySQLBackupAccessName] = data
	lab.moveStore(t, newFakeObjectDeleter())

	report := lab.renewer.RenewDue(context.Background())

	if len(report.Failed) != 1 || !strings.Contains(report.Failed[0].Error(), newTestBucket) {
		t.Fatalf("report %+v, want a refusal naming the new store", report)
	}
	if got := string(lab.mock.Secrets["org-my/"+k8s.MySQLBackupAccessName]["AWS_SESSION_TOKEN"]); got != "old" {
		t.Errorf("a MySQL credential for the wrong store was written: %q", got)
	}
}
