package service

import (
	"context"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// A backup notes the file to start from before its dump: nothing is removed while one runs.
func TestMySQLPurgeWaitsWhileABackupRuns(t *testing.T) {
	for name, tc := range map[string]struct {
		status map[string]interface{}
		purges bool
	}{
		"just created": {nil, false},
		"running":      {map[string]interface{}{"active": int64(1), "startTime": "2026-10-11T12:59:00Z"}, false},
		"retrying":     {map[string]interface{}{"failed": int64(1)}, false},
		"completed":    {map[string]interface{}{"succeeded": int64(1)}, true},
		"failed": {map[string]interface{}{"conditions": []interface{}{
			map[string]interface{}{"type": "Failed", "status": "True"}}}, true},
	} {
		t.Run(name, func(t *testing.T) {
			lab, pods := newPurgeLab(t)
			job := &unstructured.Unstructured{Object: map[string]interface{}{"apiVersion": "batch/v1", "kind": "Job"}}
			job.SetName(k8s.MySQLBackupCronJobName(lab.source.Infra) + "-manual-20261011125900")
			job.SetNamespace(lab.source.Namespace)
			if tc.status != nil {
				job.Object["status"] = tc.status
			}
			if err := lab.mock.ApplyCRD(context.Background(), k8s.JobGVR, lab.source.Namespace, job); err != nil {
				t.Fatal(err)
			}
			lab.purge(t)
			if got := len(pods.purged) > 0; got != tc.purges {
				t.Fatalf("purged %v", pods.purged)
			}
		})
	}
}
