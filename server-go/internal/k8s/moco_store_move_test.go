package k8s

import (
	"reflect"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func policyStore(t *testing.T, policy *unstructured.Unstructured) map[string]interface{} {
	t.Helper()
	bucket, found, err := unstructured.NestedMap(policy.Object, "spec", "jobConfig", "bucketConfig")
	if err != nil || !found {
		t.Fatalf("policy has no bucketConfig: %v", err)
	}
	return bucket
}

// Only where the store lives changes: the schedule, sizing, credentials
// reference and path-style addressing stay the project's.
func TestRepointMySQLBackupPolicyChangesBucketAndEndpointOnly(t *testing.T) {
	policy, err := BuildMySQLBackupPolicy(backupOpts("free"))
	if err != nil {
		t.Fatal(err)
	}
	before := policy.DeepCopy()

	moved, err := RepointMySQLBackupPolicy(policy, MySQLBackupStore{Bucket: "r2-backups", Endpoint: "https://account.r2.example", Region: "weur"})
	if err != nil {
		t.Fatal(err)
	}

	bucket := policyStore(t, moved)
	if bucket["bucketName"] != "r2-backups" || bucket["endpointURL"] != "https://account.r2.example" || bucket["region"] != "weur" {
		t.Errorf("bucketConfig %v, want the new store", bucket)
	}
	if bucket["usePathStyle"] != true || bucket["backendType"] != "s3" {
		t.Errorf("bucketConfig %v lost its addressing", bucket)
	}
	for _, path := range [][]string{{"spec", "schedule"}, {"spec", "jobConfig", "envFrom"}, {"spec", "jobConfig", "memory"}, {"spec", "jobConfig", "workVolume"}} {
		want, _, _ := unstructured.NestedFieldCopy(before.Object, path...)
		got, _, _ := unstructured.NestedFieldCopy(moved.Object, path...)
		if !reflect.DeepEqual(want, got) {
			t.Errorf("%v changed: %v -> %v", path, want, got)
		}
	}
	if policyStore(t, policy)["bucketName"] != "backups" {
		t.Error("the policy passed in was modified")
	}
}

// A store with no region must not keep the old store's region.
func TestRepointMySQLBackupPolicyDropsTheOldRegion(t *testing.T) {
	policy, err := BuildMySQLBackupPolicy(backupOpts("free"))
	if err != nil {
		t.Fatal(err)
	}
	moved, err := RepointMySQLBackupPolicy(policy, MySQLBackupStore{Bucket: "b", Endpoint: "https://e"})
	if err != nil {
		t.Fatal(err)
	}
	if region, ok := policyStore(t, moved)["region"]; ok {
		t.Errorf("region %v kept from the old store", region)
	}
}

func TestRepointMySQLBackupPolicyRefusesAStoreWithoutBucketOrEndpoint(t *testing.T) {
	policy, err := BuildMySQLBackupPolicy(backupOpts("free"))
	if err != nil {
		t.Fatal(err)
	}
	for _, store := range []MySQLBackupStore{{Endpoint: "https://e"}, {Bucket: "b"}} {
		if _, err := RepointMySQLBackupPolicy(policy, store); err == nil {
			t.Errorf("store %+v accepted", store)
		}
	}
}

func TestRepointMySQLBackupPolicyRefusesAPolicyWithoutBucketConfig(t *testing.T) {
	policy := &unstructured.Unstructured{Object: map[string]interface{}{"metadata": map[string]interface{}{"name": "p"}}}
	if _, err := RepointMySQLBackupPolicy(policy, MySQLBackupStore{Bucket: "b", Endpoint: "https://e"}); err == nil {
		t.Error("a policy with no bucketConfig was repointed")
	}
}

func TestMySQLBackupCronJobUsesStore(t *testing.T) {
	cron := MockMOCOBackupCronJob("ns", "c", "img", "https://e")
	if !MySQLBackupCronJobUsesStore(cron, MySQLBackupStore{Bucket: "backups", Endpoint: "https://e"}) {
		t.Error("a CronJob on the store was reported as elsewhere")
	}
	if MySQLBackupCronJobUsesStore(cron, MySQLBackupStore{Bucket: "other", Endpoint: "https://e"}) {
		t.Error("a CronJob on another bucket was reported as on the store")
	}
	if MySQLBackupCronJobUsesStore(cron, MySQLBackupStore{Bucket: "backups", Endpoint: "https://other"}) {
		t.Error("a CronJob on another endpoint was reported as on the store")
	}
}
