package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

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
	lab.notices.DataDisk(context.Background(), lab.inst, 85, 0)
	lab.notices.Flush(context.Background())
	if len(lab.sender.sent) != 1 {
		t.Fatalf("sent %d", len(lab.sender.sent))
	}
	body := lab.sender.sent[0].TextBody
	if !strings.Contains(body, "your own data") || !strings.Contains(body, "read-only") || strings.Contains(body, "waiting") {
		t.Errorf("the mail:\n%s", body)
	}
}

type noClusterReads struct{ *k8s.MockClient }

func (noClusterReads) GetCRD(context.Context, schema.GroupVersionResource, string, string) (*unstructured.Unstructured, error) {
	return nil, errors.New("the API server does not answer")
}

// The volume is the wrong figure for a database whose kind is not known.
func TestNoDiskFigureWhenTheClusterCannotBeRead(t *testing.T) {
	inst := &domain.DatabaseInstance{ProjectID: "pg", Namespace: "org-pg", Status: "ACTIVE",
		DBType: domain.PostgreSQL, Tier: domain.Free, DatabaseName: "app"}
	svc, mock := newDiskMetricsService(t, inst, func(_ string, cmd []string) (string, error) {
		if cmd[0] == "df" {
			return dfOutput("8388608", "7340032"), nil
		}
		return diskTestExporter, nil
	}, "pg-postgres-1")
	svc.k8sClient = noClusterReads{mock}

	m, err := svc.GetCurrentMetrics(context.Background(), "pg")
	if err != nil {
		t.Fatal(err)
	}
	if m.DiskUsagePercent != nil || m.DiskSizeBytes != nil {
		t.Fatalf("a figure was given: %v of %v", m.DiskUsedBytes, m.DiskSizeBytes)
	}
}

func TestADatabaseOpenedAgainOverItsPlanIsToldItsLineNotReadOnlyAt100(t *testing.T) {
	lab := newDiskLab(t, "owner@example.test")
	lab.inst.Tier = domain.Free
	lab.notices.DataDisk(context.Background(), lab.inst, 104, 5<<30+1<<29)
	lab.notices.Flush(context.Background())
	if len(lab.sender.sent) != 1 {
		t.Fatalf("sent %d", len(lab.sender.sent))
	}
	mail := lab.sender.sent[0]
	for _, want := range []string{"do not grow past 5.5 GB", "less room than at the last opening", "write to support for a larger disk"} {
		if !strings.Contains(mail.TextBody, want) {
			t.Errorf("the mail does not say %q:\n%s", want, mail.TextBody)
		}
	}
	if strings.Contains(mail.TextBody, "becomes read-only") || !strings.Contains(mail.Subject, "over its plan's disk size") {
		t.Errorf("%s\n%s", mail.Subject, mail.TextBody)
	}
}

func TestTheOverPlanWarningClosesWithANewHoldAndMailsAgainAtTheNextOpening(t *testing.T) {
	lab := newDiskLab(t, "owner@example.test")
	over := func() {
		lab.notices.DataDisk(context.Background(), lab.inst, 104, 5<<30+1<<29)
		lab.notices.Flush(context.Background())
	}
	over()
	lab.readOnly(true, false)
	if _, open := lab.open()[diskOverPlanMetric]; open {
		t.Fatal("still open while held")
	}
	lab.readOnly(false, false)
	before := len(lab.sender.sent)
	over()
	if len(lab.sender.sent) != before+1 {
		t.Fatalf("sent %d more mails at the next opening, want one", len(lab.sender.sent)-before)
	}
}

func TestTheDataWarningAdvisesNothingThatNeedsRoomForASecondCopy(t *testing.T) {
	for tier, wayOut := range map[domain.TierType]string{domain.Free: "write to support for a larger disk", domain.Standard: "make the disk larger"} {
		lab := newDiskLab(t, "owner@example.test")
		lab.inst.Tier = tier
		if err := lab.instances.Update(lab.inst); err != nil {
			t.Fatal(err)
		}
		lab.notices.DataDisk(context.Background(), lab.inst, 85, 0)
		lab.notices.Flush(context.Background())
		body := lab.sender.sent[0].TextBody
		if strings.Contains(body, "VACUUM FULL") || !strings.Contains(body, wayOut) {
			t.Errorf("%s:\n%s", tier, body)
		}
	}
}

func TestTheDataWarningPromisesNoReadOnlyWithTheGuardOff(t *testing.T) {
	t.Setenv("EXCALIBASE_DISK_GUARD_ENABLED", "false")
	if text := dataDiskMessage(&domain.DatabaseInstance{}, 90); strings.Contains(text, "read-only") {
		t.Errorf("%s", text)
	}
}

func TestADocumentDatabaseIsToldOfDocumentsAndCollections(t *testing.T) {
	lab := newDiskLab(t, "owner@example.test")
	lab.inst.DocumentDB = true
	if err := lab.instances.Update(lab.inst); err != nil {
		t.Fatal(err)
	}
	lab.notices.DataDisk(context.Background(), lab.inst, 85, 0)
	lab.notices.Flush(context.Background())
	lab.notices.DataDisk(context.Background(), lab.inst, 105, 6<<30)
	lab.notices.Flush(context.Background())
	if len(lab.sender.sent) != 2 {
		t.Fatalf("sent %d", len(lab.sender.sent))
	}
	for _, mail := range lab.sender.sent {
		body := mail.TextBody
		if strings.Contains(body, "DELETE") || strings.Contains(body, "Rows") || !strings.Contains(body, "collection") {
			t.Errorf("speaks of SQL:\n%s", body)
		}
	}
}
