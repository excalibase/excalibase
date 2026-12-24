package service

import (
	"context"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// Seen after a very fast fill: the database filled before its backups could follow, was given its extra
// gigabyte and was held as "our uploads". The files have since left, 928 MB read as free, and all of it is
// the extra gigabyte: the hold stays, and its words have to change by themselves, with one more mail.
func TestAHoldBlamedOnUploadsIsCorrectedOnceTheyWorkAgain(t *testing.T) {
	lab := newRescueLab(t)
	sender, mailLog := &diskMailSender{}, newMemDiskMailLog()
	notices := NewCustomerDiskNotices(lab.alerts, lab.svc.store, diskAudience{recipients: []string{"owner@example.test"}},
		sender, mailLog, DiskNoticeConfig{From: "no-reply@example.test", StudioURL: "https://studio.example.test/"})
	lab.guard.notices = notices
	look := func(times int) {
		for range times {
			lab.looks(1)
			notices.Flush(context.Background())
		}
	}
	lab.disk.availableKiB, lab.disk.waiting, lab.disk.archiver = kib(0.3), 100, "400|9|t"
	look(1)
	// The disk fills all the same: the operator stops the database, which gets its gigabyte and comes back.
	setPhase := func(phase string) {
		cluster := opsCluster(t, lab.mock)
		cluster.Object["status"] = map[string]interface{}{"phase": phase}
		if err := lab.mock.UpdateCRD(context.Background(), k8s.CNPGClusterGVR, testOpsDBNS, cluster); err != nil {
			t.Fatal(err)
		}
	}
	setPhase(k8s.ClusterNotEnoughDisk)
	look(1)
	setPhase("Cluster in healthy state")
	lab.disk.sizeKiB, lab.disk.availableKiB = guardDiskSizeKiB+kib(0.97), kib(0.3)+kib(0.97)
	look(2)
	if len(sender.sent) != 1 || !strings.Contains(sender.sent[0].TextBody, "problem on our side") {
		t.Fatalf("mails before: %d", len(sender.sent))
	}

	lab.disk.availableKiB, lab.disk.waiting, lab.disk.archiver = 950_120, 0, "3|0|f"
	look(5)

	lab.wantHeld(true)
	open := lab.alerts.GetActiveAlertsForProject(testOpsDB)
	var shown []domain.Alert
	for _, alert := range open {
		if strings.HasPrefix(alert.Metric, readOnlyMetric) {
			shown = append(shown, alert)
		}
	}
	if len(shown) != 1 || shown[0].Metric != readOnlyRescuedMetric || !strings.Contains(shown[0].Message, "disk is nearly full") {
		t.Fatalf("banner: %+v", shown)
	}
	if len(sender.sent) != 2 {
		t.Fatalf("mails: %d", len(sender.sent))
	}
	body := sender.sent[1].TextBody
	for _, want := range []string{"SET TRANSACTION READ WRITE", "This needs you"} {
		if !strings.Contains(body, want) {
			t.Errorf("the correcting mail does not say %q:\n%s", want, body)
		}
	}
}
