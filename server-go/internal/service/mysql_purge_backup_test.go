package service

import (
	"context"
	"io"
	"strings"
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
			lab.source.BackupEnabled = boolPtr(true)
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

// endingBackupPods records a new backup on the cluster when the copies are asked what they have
// applied: a backup that ended while the purge was under way, whose job no longer shows as running.
type endingBackupPods struct {
	*purgePods
	end func()
}

func (p *endingBackupPods) StreamExecInPod(ctx context.Context, namespace, pod, container string, cmd []string, stdin io.Reader, stdout io.Writer) error {
	if stdin == nil {
		return p.purgePods.StreamExecInPod(ctx, namespace, pod, container, cmd, stdin, stdout)
	}
	statements, err := io.ReadAll(stdin)
	if err != nil {
		return err
	}
	if end := p.end; end != nil && strings.Contains(string(statements), "gtid_executed") {
		p.end = nil
		end()
	}
	return p.purgePods.StreamExecInPod(ctx, namespace, pod, container, cmd, strings.NewReader(string(statements)), stdout)
}

func TestMySQLPurgeStopsWhenABackupEndedMeanwhile(t *testing.T) {
	lab, inner := newPurgeLab(t)
	lab.source.BackupEnabled = boolPtr(true)
	cluster := lab.mock.CRDs[sourceClusterKey]
	before, _ := mysqlBackupSourceOf(cluster)
	lab.adapter.SetPodStreamer(&endingBackupPods{purgePods: inner, end: func() {
		for field, value := range map[string]string{"time": "2026-10-11T13:00:00Z", "binlogFilename": "binlog.000006"} {
			if err := unstructured.SetNestedField(cluster.Object, value, "status", "backup", field); err != nil {
				t.Fatal(err)
			}
		}
	}})
	lab.purge(t)
	if after, _ := mysqlBackupSourceOf(cluster); after == before {
		t.Fatal("the test did not change the backup noted")
	}
	if len(inner.purged) != 0 {
		t.Fatalf("purged %v by the run before", inner.purged)
	}
}
