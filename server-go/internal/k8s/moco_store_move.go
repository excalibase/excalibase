package k8s

import (
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// policyBucketConfig is the field of a BackupPolicy job config that names its store.
const (
	policyJobConfig    = "jobConfig"
	policyBucketConfig = "bucketConfig"
)

// policyStorePath is where a BackupPolicy keeps its store.
var policyStorePath = []string{"spec", policyJobConfig, policyBucketConfig}

// RepointMySQLBackupPolicy returns a copy of policy whose jobs use store's
// bucket and endpoint. Schedule, sizing, credentials reference, work volume
// and path-style addressing are kept; the region is the new store's, or none,
// so the old store's region never carries over. policy is not modified.
func RepointMySQLBackupPolicy(policy *unstructured.Unstructured, store MySQLBackupStore) (*unstructured.Unstructured, error) {
	if store.Bucket == "" || store.Endpoint == "" {
		return nil, fmt.Errorf("moving backup policy %s needs the new store's bucket and endpoint", policy.GetName())
	}
	bucket, found, _ := unstructured.NestedMap(policy.Object, policyStorePath...)
	if !found {
		return nil, fmt.Errorf("backup policy %s has no bucket config", policy.GetName())
	}
	bucket["bucketName"] = store.Bucket
	bucket["endpointURL"] = store.Endpoint
	if store.Region != "" {
		bucket["region"] = store.Region
	} else {
		delete(bucket, "region")
	}
	moved := policy.DeepCopy()
	if err := unstructured.SetNestedMap(moved.Object, bucket, policyStorePath...); err != nil {
		return nil, err
	}
	return moved, nil
}

// MySQLBackupCronJobUsesStore reports whether MOCO's backup CronJob already
// names store's bucket and endpoint. MOCO renders both into the job's
// arguments: --endpoint=<url>, then the bucket as the first argument that is
// not a flag after the subcommand.
func MySQLBackupCronJobUsesStore(cronJob *unstructured.Unstructured, store MySQLBackupStore) bool {
	container, err := mocoBackupContainer(cronJob)
	if err != nil {
		return false
	}
	args, _ := container["args"].([]interface{})
	var bucket, endpoint string
	for i, raw := range args {
		arg, _ := raw.(string)
		switch {
		case i == 0:
		case strings.HasPrefix(arg, mocoEndpointFlag):
			endpoint = strings.TrimPrefix(arg, mocoEndpointFlag)
		case !strings.HasPrefix(arg, "-") && bucket == "":
			bucket = arg
		}
	}
	return bucket == store.Bucket && endpoint == store.Endpoint
}
