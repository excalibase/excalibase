package service

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/tenantcert"
)

// EXC-1122: an unpromoted read replica holds no platform login and takes no writes, so the role reconcile and
// the certificate renewal leave it alone.

func (h *renewalHarness) setKind(t *testing.T, kind domain.DatabaseKind) {
	t.Helper()
	inst, err := h.store.FindByProjectID(renewProject)
	if err != nil {
		t.Fatal(err)
	}
	inst.Kind = kind
	if err := h.store.Update(inst); err != nil {
		t.Fatal(err)
	}
}

func TestReconcileProjectRoles_LeavesAnUnpromotedReadReplicaAlone(t *testing.T) {
	h := newRotationHarness(t)
	h.seedPreSchedulerCluster(t)
	inst, err := h.store.FindByProjectID(rotProject)
	if err != nil {
		t.Fatal(err)
	}
	inst.Kind, inst.SourceProjectID = domain.KindReadReplica, "source"
	if err := h.store.Update(inst); err != nil {
		t.Fatal(err)
	}

	if report := h.svc.ReconcileProjectRoles(context.Background()); report.Reconciled != 0 || len(report.Failed) != 0 {
		t.Fatalf("report = %+v", report)
	}
	if len(h.kube.ExecCommands) != 0 || len(h.kube.ExecStdin) != 0 {
		t.Fatal("the replica's database was reached")
	}
}

func TestRenewDue_LeavesAReadReplicaAloneAndRenewsItOncePromoted(t *testing.T) {
	h := newRenewalHarness(t, "ACTIVE")
	h.setKind(t, domain.KindReadReplica)
	before := h.notAfter(t, roleApp)
	h.now = h.now.Add(tenantcert.Validity - tenantcert.RenewBefore + time.Hour)

	report := h.renewer.RenewDue(context.Background())
	if report.Renewed != 0 || len(report.Failed) != 0 || len(h.restarted) != 0 || !h.notAfter(t, roleApp).Equal(before) {
		t.Fatalf("an unpromoted replica was worked on: %+v, restarted %v", report, h.restarted)
	}

	h.setKind(t, domain.KindPrimary)
	report = h.renewer.RenewDue(context.Background())
	if report.Renewed != 1 || len(report.Failed) != 0 || !h.notAfter(t, roleApp).After(before) {
		t.Fatalf("the promoted database was not renewed: %+v", report)
	}
}

// An install that upgrades may hold an alert the old pass raised for a replica: the next pass closes it.
func TestRenewDue_ClosesAnAlertRaisedForAReadReplica(t *testing.T) {
	h := newRenewalHarness(t, "ACTIVE")
	h.setKind(t, domain.KindReadReplica)
	clear(h.vault.data) // a replica files no platform login, which is what the old pass failed on
	alerts := NewAlertingService(t.TempDir())
	alerts.Track("", roleCertMetricPrefix+renewProject, true, func() domain.Alert {
		return domain.Alert{ID: "left-by-an-older-server", Severity: "CRITICAL", Timestamp: &domain.FlexTime{Time: h.now}}
	})
	h.renewer.SetAlerts(alerts, nil, time.Hour)

	h.renewer.RenewDue(context.Background())
	if open := alerts.GetActiveAlerts(); len(open) != 0 {
		t.Fatalf("alerts still open: %+v", open)
	}
}
