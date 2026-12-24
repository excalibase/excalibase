package service

import (
	"context"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// EXC-1260: a database whose volume has room is measured as the customer's own data against the plan's
// disk, so the 80 % warning and the meter never count the platform's logs.
func TestADatabaseWithRoomIsMeasuredAsDataOnThePlanDisk(t *testing.T) {
	inst := &domain.DatabaseInstance{ProjectID: "pg", Namespace: "org-pg", Status: "ACTIVE",
		DBType: domain.PostgreSQL, Tier: domain.Free, DatabaseName: "app"}
	var sizedPaths []string
	svc, mock := newDiskMetricsService(t, inst, func(_ string, cmd []string) (string, error) {
		switch {
		case cmd[0] == "df":
			return dfOutput("8388608", "7340032"), nil // the volume is fuller: 7 of 8 GiB with the logs
		case cmd[0] == "sh" && strings.Contains(cmd[len(cmd)-1], "du -sk"):
			sizedPaths = append(sizedPaths, cmd[len(cmd)-1])
			return "1048576\n", nil // 1 GiB of data
		}
		return diskTestExporter, nil
	}, "pg-postgres-1")
	cluster := &unstructured.Unstructured{Object: map[string]interface{}{"apiVersion": "postgresql.cnpg.io/v1", "kind": "Cluster",
		"metadata": map[string]interface{}{"name": "pg-postgres", "namespace": "org-pg",
			"annotations": map[string]interface{}{k8s.DiskRoomAnnotation: "3Gi"}},
		"spec": map[string]interface{}{"storage": map[string]interface{}{"size": "8Gi"}}}}
	mock.CRDs["org-pg/pg-postgres"] = cluster

	m, err := svc.GetCurrentMetrics(context.Background(), "pg")
	if err != nil {
		t.Fatal(err)
	}
	if m.DiskUsagePercent == nil || *m.DiskUsagePercent != 20 {
		t.Fatalf("diskUsagePercent = %v, want 20: 1 GiB of data on a 5 GiB plan disk", m.DiskUsagePercent)
	}
	if m.DiskSizeBytes == nil || *m.DiskSizeBytes != 5<<30 || *m.DiskUsedBytes != 1<<30 {
		t.Errorf("disk bytes = %v of %v", m.DiskUsedBytes, m.DiskSizeBytes)
	}
	if len(sizedPaths) != 1 || !strings.Contains(sizedPaths[0], "$PGDATA/base") {
		t.Errorf("sized %v, want the database files only", sizedPaths)
	}
}

func TestTheWarningOfADatabaseWithRoomSpeaksOfItsDataAndReadOnly(t *testing.T) {
	lab := newDiskLab(t, "owner@example.test")
	lab.notices.DataDisk(context.Background(), lab.inst, 85)
	lab.notices.Flush(context.Background())
	if len(lab.sender.sent) != 1 {
		t.Fatalf("sent %d", len(lab.sender.sent))
	}
	body := lab.sender.sent[0].TextBody
	if !strings.Contains(body, "your own data") || !strings.Contains(body, "read-only") || strings.Contains(body, "waiting") {
		t.Errorf("the mail:\n%s", body)
	}
}
