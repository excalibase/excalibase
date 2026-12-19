package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const (
	mysqlOldBucket   = "rustfs-backups"
	mysqlOldEndpoint = "http://rustfs.excalibase.svc:9000"
	mysqlNewBucket   = "r2-backups"
	mysqlNewEndpoint = "https://account.r2.example"
)

func mysqlMovedStore() *domain.S3Credentials {
	moved := platformStore()
	moved.Bucket, moved.Endpoint = mysqlNewBucket, mysqlNewEndpoint
	moved.AccessKeyID, moved.SecretAccessKey = "r2-key", "r2-secret"
	return moved
}

// mysqlMoveLab is the renewal lab plus the MOCO that rewrites a CronJob from
// its policy when the test says it has caught up.
type mysqlMoveLab struct {
	*renewalLab
	mocoCatchesUp func()
}

func newMySQLMoveLab(t *testing.T) *mysqlMoveLab {
	t.Helper()
	return &mysqlMoveLab{renewalLab: newRenewalLab(t)}
}

// mocoCronJob is what MOCO does with a BackupPolicy: its CronJob names the policy's
// bucket and endpoint.
func mocoCronJob(ns, cluster, bucket, endpoint string) *unstructured.Unstructured {
	cron := k8s.MockMOCOBackupCronJob(ns, cluster, "moco-backup", endpoint)
	containers, _, _ := unstructured.NestedSlice(cron.Object, "spec", "jobTemplate", "spec", "template", "spec", "containers")
	container := containers[0].(map[string]interface{})
	args := container["args"].([]interface{})
	args[len(args)-3] = bucket
	_ = unstructured.SetNestedSlice(cron.Object, containers, "spec", "jobTemplate", "spec", "template", "spec", "containers")
	return cron
}

// mysqlArchivingProject registers a MySQL project backing up to the OLD
// store: policy, CronJob and credential Secret all name it.
func (lab *mysqlMoveLab) mysqlArchivingProject(t *testing.T, id, status string) {
	t.Helper()
	enabled := true
	ns := "org-" + id
	if err := lab.store.Create(&domain.DatabaseInstance{
		ProjectID: id, OrgID: "org", Namespace: ns, Status: status,
		DBType: domain.MySQL, DeploymentMode: domain.ModeK8s, BackupEnabled: &enabled,
	}); err != nil {
		t.Fatal(err)
	}
	data, err := k8s.MySQLBackupAccessNameData(&domain.S3Credentials{
		AccessKeyID: "old", SecretAccessKey: "old", SessionToken: "old", ExpiresAt: lab.now.Add(time.Hour),
		IssuedBy: k8s.BackupKeyFingerprint(platformStore()), Bucket: mysqlOldBucket, Endpoint: mysqlOldEndpoint,
	})
	if err != nil {
		t.Fatal(err)
	}
	lab.mock.Secrets[ns+"/"+k8s.MySQLBackupAccessName] = data
	plan := config.TierConfig{Instances: 1, StorageSize: "1Gi", CPU: "0.5", Memory: "512Mi", StatementTimeout: "15s"}
	policy, err := k8s.BuildMySQLBackupPolicy(k8s.MySQLBackupOpts{
		ProjectID: id, Namespace: ns, Schedule: "0 */6 * * *", Plan: plan, Disk: "1Gi",
		Store: k8s.MySQLBackupStore{Bucket: mysqlOldBucket, Endpoint: mysqlOldEndpoint, PathStyle: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	lab.mock.CRDs[ns+"/"+policy.GetName()] = policy
	names := domain.NewInfraNames(id)
	lab.mock.CRDs[ns+"/"+k8s.MySQLBackupCronJobName(names)] = mocoCronJob(ns, names.MySQLCluster(), mysqlOldBucket, mysqlOldEndpoint)
	// MOCO rewrites the CronJob from the policy a moment after the policy changes.
	lab.mocoCatchesUp = func() {
		current := lab.mock.CRDs[ns+"/"+policy.GetName()]
		bucket, _, _ := unstructured.NestedString(current.Object, "spec", "jobConfig", "bucketConfig", "bucketName")
		endpoint, _, _ := unstructured.NestedString(current.Object, "spec", "jobConfig", "bucketConfig", "endpointURL")
		lab.mock.CRDs[ns+"/"+k8s.MySQLBackupCronJobName(names)] = mocoCronJob(ns, names.MySQLCluster(), bucket, endpoint)
	}
}

func (lab *mysqlMoveLab) moveMySQLStore(t *testing.T, objects ObjectDeleter) {
	t.Helper()
	lab.renewer.cfg.Storage = StaticBackupStorage(mysqlMovedStore())
	lab.renewer.cfg.Issuer = newTestIssuer(t, lab.minter, objects)
	lab.renewer.pause = func(context.Context, time.Duration) {
		if lab.mocoCatchesUp != nil {
			lab.mocoCatchesUp()
		}
	}
}

func (lab *mysqlMoveLab) mysqlPolicyStore(id string) (bucket, endpoint string) {
	policy := lab.mock.CRDs["org-"+id+"/"+k8s.MySQLBackupPolicyName(domain.NewInfraNames(id))]
	bucket, _, _ = unstructured.NestedString(policy.Object, "spec", "jobConfig", "bucketConfig", "bucketName")
	endpoint, _, _ = unstructured.NestedString(policy.Object, "spec", "jobConfig", "bucketConfig", "endpointURL")
	return bucket, endpoint
}

func (lab *mysqlMoveLab) mysqlSecretStore(id string) (bucket, endpoint string) {
	secret := lab.mock.Secrets["org-"+id+"/"+k8s.MySQLBackupAccessName]
	return string(secret[k8s.BackupCredentialsBucketKey]), string(secret[k8s.BackupCredentialsEndpointKey])
}

func (lab *mysqlMoveLab) mysqlBackupJobs(id string) []string {
	var names []string
	for key, obj := range lab.mock.CRDs {
		if obj.GetKind() == "Job" && strings.HasPrefix(key, "org-"+id+"/") {
			names = append(names, obj.GetName())
		}
	}
	return names
}

func captureMySQLMoveLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })
	return &buf
}

func TestMySQLStoreChangeMovesPolicyAndCredentialsAndRequestsAFullBackup(t *testing.T) {
	lab := newMySQLMoveLab(t)
	lab.mysqlArchivingProject(t, "my", "ACTIVE")
	logged := captureMySQLMoveLog(t)
	lab.moveMySQLStore(t, newFakeObjectDeleter())

	report := lab.renewer.RenewDue(context.Background())

	if len(report.Failed) != 0 || report.Renewed != 1 {
		t.Fatalf("report %+v, want the project moved without failures", report)
	}
	if bucket, endpoint := lab.mysqlPolicyStore("my"); bucket != mysqlNewBucket || endpoint != mysqlNewEndpoint {
		t.Errorf("BackupPolicy names bucket %q at %q, want the new store", bucket, endpoint)
	}
	if bucket, endpoint := lab.mysqlSecretStore("my"); bucket != mysqlNewBucket || endpoint != mysqlNewEndpoint {
		t.Errorf("credential Secret names bucket %q at %q, want the new store", bucket, endpoint)
	}
	secret := lab.mock.Secrets["org-my/"+k8s.MySQLBackupAccessName]
	wantPrefix := k8s.MOCOBackupPrefix("org-my", domain.NewInfraNames("my"))
	if string(secret["AWS_SESSION_TOKEN"]) != "token-"+wantPrefix {
		t.Errorf("token %q was not minted for %s", secret["AWS_SESSION_TOKEN"], wantPrefix)
	}
	if got := lab.minter.parents[len(lab.minter.parents)-1]; got.Bucket != mysqlNewBucket || got.AccessKeyID != "r2-key" {
		t.Errorf("minted from parent %+v, want the new store's key", got)
	}
	if jobs := lab.mysqlBackupJobs("my"); len(jobs) != 1 || !strings.Contains(jobs[0], "-manual-") {
		t.Errorf("first backup: %v, want one manual run from the CronJob", jobs)
	}
	if _, ok := lab.mock.Secrets["org-my/"+k8s.BackupCredentialsSecretName]; ok {
		t.Error("a CNPG credential was written for a MySQL project")
	}
	for _, want := range []string{"my", mysqlOldBucket, mysqlNewBucket, "not deleted"} {
		if !strings.Contains(logged.String(), want) {
			t.Errorf("log %q does not say %q", logged.String(), want)
		}
	}
}

// The credential Secret is what marks the move done, so it goes last: with
// the policy update failing, the Secret still names the old store and the
// next pass retries.
func TestMySQLStoreChangePolicyFailureLeavesTheSecretOnTheOldStoreAndRetries(t *testing.T) {
	lab := newMySQLMoveLab(t)
	lab.mysqlArchivingProject(t, "my", "ACTIVE")
	lab.moveMySQLStore(t, newFakeObjectDeleter())
	lab.mock.UpdateCRDError = errors.New("apiserver down")

	report := lab.renewer.RenewDue(context.Background())

	if len(report.Failed) != 1 {
		t.Fatalf("report %+v, want one failure", report)
	}
	if bucket, _ := lab.mysqlSecretStore("my"); bucket != mysqlOldBucket {
		t.Errorf("Secret names %q after a failed policy update, want the old store (the retry marker)", bucket)
	}
	if jobs := lab.mysqlBackupJobs("my"); len(jobs) != 0 {
		t.Errorf("backup requested after a failed move: %v", jobs)
	}

	lab.mock.UpdateCRDError = nil
	report = lab.renewer.RenewDue(context.Background())
	if len(report.Failed) != 0 || report.Renewed != 1 {
		t.Fatalf("retry %+v, want the project moved", report)
	}
	if bucket, _ := lab.mysqlSecretStore("my"); bucket != mysqlNewBucket {
		t.Errorf("Secret names %q after the retry, want the new store", bucket)
	}
}

func TestMySQLStoreChangeSecretFailureIsRetriedWithoutAnotherBackup(t *testing.T) {
	lab := newMySQLMoveLab(t)
	lab.mysqlArchivingProject(t, "my", "ACTIVE")
	lab.moveMySQLStore(t, newFakeObjectDeleter())
	lab.mock.UpdateSecretError = errors.New("secret write failed")

	if report := lab.renewer.RenewDue(context.Background()); len(report.Failed) != 1 {
		t.Fatalf("report %+v, want one failure", report)
	}
	if jobs := lab.mysqlBackupJobs("my"); len(jobs) != 0 {
		t.Errorf("backup requested before the move finished: %v", jobs)
	}
	lab.mock.UpdateSecretError = nil
	if report := lab.renewer.RenewDue(context.Background()); len(report.Failed) != 0 || report.Renewed != 1 {
		t.Fatalf("retry %+v", report)
	}
	if bucket, _ := lab.mysqlSecretStore("my"); bucket != mysqlNewBucket {
		t.Errorf("Secret names %q after the retry", bucket)
	}
	// A settled project is neither written nor backed up again.
	lab.now = lab.now.Add(time.Minute)
	before := len(lab.mysqlBackupJobs("my"))
	if report := lab.renewer.RenewDue(context.Background()); report.Renewed != 0 || len(lab.mysqlBackupJobs("my")) != before {
		t.Errorf("settled project touched again: %+v", report)
	}
}

func TestMySQLStoreChangeNeverTouchesTheOldBackups(t *testing.T) {
	lab := newMySQLMoveLab(t)
	lab.mysqlArchivingProject(t, "my", "ACTIVE")
	objects := newFakeObjectDeleter()
	lab.moveMySQLStore(t, objects)

	lab.renewer.RenewDue(context.Background())

	if len(objects.deleteCalls) != 0 {
		t.Errorf("objects deleted: %v", objects.deleteCalls)
	}
	if objects.lastBucket != mysqlNewBucket {
		t.Errorf("listed bucket %q, want only the new store opened", objects.lastBucket)
	}
}

// Control for the refusal below: same setup, prefix empty, move happens.
func TestMySQLStoreChangeIsRefusedWhenTheNewPrefixIsUsed(t *testing.T) {
	lab := newMySQLMoveLab(t)
	lab.mysqlArchivingProject(t, "my", "ACTIVE")
	prefix := k8s.MOCOBackupPrefix("org-my", domain.NewInfraNames("my"))
	lab.moveMySQLStore(t, newFakeObjectDeleter(prefix+"20260101-000000/dump.tar"))

	report := lab.renewer.RenewDue(context.Background())

	if len(report.Failed) != 1 || !errors.Is(report.Failed[0], ErrBackupPrefixInUse) {
		t.Fatalf("report %+v, want a refusal because the prefix is used", report)
	}
	if bucket, _ := lab.mysqlPolicyStore("my"); bucket != mysqlOldBucket {
		t.Errorf("policy moved to %q despite the refusal", bucket)
	}
	if bucket, _ := lab.mysqlSecretStore("my"); bucket != mysqlOldBucket {
		t.Errorf("Secret moved to %q despite the refusal", bucket)
	}
}

// Binlogs the platform itself shipped to the new store before the move, for a
// run that stayed in the old one, are not another owner's backups.
func TestMySQLStoreChangeMovesDespiteBinlogsAlreadyShippedToTheNewStore(t *testing.T) {
	lab := newMySQLMoveLab(t)
	lab.mysqlArchivingProject(t, "my", "ACTIVE")
	shipped := k8s.MOCOBackupPrefix("org-my", domain.NewInfraNames("my")) + "excalibase-binlogs/20261219-200452/"
	objects := newFakeObjectDeleter(shipped+"binlog.000001.gz", shipped+"shipped.json")
	lab.moveMySQLStore(t, objects)

	report := lab.renewer.RenewDue(context.Background())

	if len(report.Failed) != 0 || report.Renewed != 1 {
		t.Fatalf("report %+v, want the project moved", report)
	}
	if bucket, _ := lab.mysqlSecretStore("my"); bucket != mysqlNewBucket {
		t.Errorf("Secret names %q, want the new store", bucket)
	}
	if len(objects.deleteCalls) != 0 {
		t.Errorf("objects deleted: %v", objects.deleteCalls)
	}
}

// Shipped binlogs hide nothing: anything else under the prefix still refuses
// the move, wherever it sorts and however many pages precede it.
func TestMySQLStoreChangeIsRefusedWhenMoreThanShippedBinlogsAreThere(t *testing.T) {
	prefix := k8s.MOCOBackupPrefix("org-my", domain.NewInfraNames("my"))
	var shipped []string
	for i := 0; i < maxDeleteBatch+5; i++ {
		shipped = append(shipped, fmt.Sprintf("%sexcalibase-binlogs/20261219-200452/binlog.%06d.gz", prefix, i))
	}
	for name, keys := range map[string][]string{
		"a run before them": append([]string{prefix + "20260101-000000/dump.tar"}, shipped...),
		"an object after":   append(append([]string{}, shipped...), prefix+"zz/dump.tar"),
	} {
		t.Run(name, func(t *testing.T) {
			lab := newMySQLMoveLab(t)
			lab.mysqlArchivingProject(t, "my", "ACTIVE")
			lab.moveMySQLStore(t, newFakeObjectDeleter(keys...))

			report := lab.renewer.RenewDue(context.Background())

			if len(report.Failed) != 1 || !errors.Is(report.Failed[0], ErrBackupPrefixInUse) {
				t.Fatalf("report %+v, want a refusal because the prefix is used", report)
			}
			if bucket, _ := lab.mysqlSecretStore("my"); bucket != mysqlOldBucket {
				t.Errorf("Secret moved to %q despite the refusal", bucket)
			}
		})
	}
}

func TestMySQLStoreChangeMintFailureChangesNothing(t *testing.T) {
	lab := newMySQLMoveLab(t)
	lab.mysqlArchivingProject(t, "my", "ACTIVE")
	lab.moveMySQLStore(t, newFakeObjectDeleter())
	lab.minter.err = errors.New("sts down")

	if report := lab.renewer.RenewDue(context.Background()); len(report.Failed) != 1 {
		t.Fatalf("report %+v, want one failure", report)
	}
	if bucket, _ := lab.mysqlPolicyStore("my"); bucket != mysqlOldBucket {
		t.Errorf("policy moved to %q though no credential could be minted", bucket)
	}
}

func TestMySQLStorePausedProjectIsMovedWithoutABackupRequest(t *testing.T) {
	lab := newMySQLMoveLab(t)
	lab.mysqlArchivingProject(t, "my", string(domain.StatusPaused))
	logged := captureMySQLMoveLog(t)
	lab.moveMySQLStore(t, newFakeObjectDeleter())

	report := lab.renewer.RenewDue(context.Background())

	if len(report.Failed) != 0 || report.Renewed != 1 {
		t.Fatalf("report %+v", report)
	}
	if bucket, _ := lab.mysqlSecretStore("my"); bucket != mysqlNewBucket {
		t.Errorf("Secret names %q, want the new store", bucket)
	}
	if jobs := lab.mysqlBackupJobs("my"); len(jobs) != 0 {
		t.Errorf("backup requested for a paused project: %v", jobs)
	}
	if !strings.Contains(logged.String(), "not running") {
		t.Errorf("log %q does not say the first backup is left to the schedule", logged.String())
	}
}

// MOCO has not rewritten its CronJob from the policy: a manual run from it
// would still write to the old bucket. The move stands; the schedule runs
// the first backup.
func TestMySQLStoreChangeDoesNotBackUpFromACronJobStillOnTheOldStore(t *testing.T) {
	lab := newMySQLMoveLab(t)
	lab.mysqlArchivingProject(t, "my", "ACTIVE")
	logged := captureMySQLMoveLog(t)
	lab.moveMySQLStore(t, newFakeObjectDeleter())
	lab.mocoCatchesUp = nil

	report := lab.renewer.RenewDue(context.Background())

	if len(report.Failed) != 0 || report.Renewed != 1 {
		t.Fatalf("report %+v, want the move to stand", report)
	}
	if jobs := lab.mysqlBackupJobs("my"); len(jobs) != 0 {
		t.Errorf("backup started from a CronJob on the old store: %v", jobs)
	}
	if !strings.Contains(logged.String(), "left to the schedule") {
		t.Errorf("log %q does not say the first backup is left to the schedule", logged.String())
	}
	if bucket, _ := lab.mysqlSecretStore("my"); bucket != mysqlNewBucket {
		t.Errorf("Secret names %q, want the new store", bucket)
	}
}

func TestMySQLStoreChangeBackupFailureLeavesTheMoveStanding(t *testing.T) {
	lab := newMySQLMoveLab(t)
	lab.mysqlArchivingProject(t, "my", "ACTIVE")
	lab.moveMySQLStore(t, newFakeObjectDeleter())
	lab.mock.CRDError = errors.New("job quota")

	report := lab.renewer.RenewDue(context.Background())

	if len(report.Failed) != 0 || report.Renewed != 1 {
		t.Fatalf("report %+v, want the move to stand", report)
	}
	if bucket, _ := lab.mysqlSecretStore("my"); bucket != mysqlNewBucket {
		t.Errorf("Secret names %q, want the new store", bucket)
	}
}
