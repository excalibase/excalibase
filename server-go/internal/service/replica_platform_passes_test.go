package service

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/tenantcert"
)

// EXC-1122: an unpromoted read replica holds no platform login and takes no writes, so the role reconcile and
// the certificate renewal leave its logins alone. The renewal keeps its copy of the source's authority (EXC-1600).

func (h *renewalHarness) setKind(t *testing.T, kind domain.DatabaseKind) {
	t.Helper()
	inst, err := h.store.FindByProjectID(renewProject)
	if err != nil {
		t.Fatal(err)
	}
	inst.Kind, inst.SourceProjectID = kind, ""
	if kind == domain.KindReadReplica {
		inst.SourceProjectID = passSource
		h.addPassSource(t)
		inst.Infra = domain.NewInfraNames(renewProject)
		h.kube.Secrets[inst.Namespace+"/"+replicaSecretsOf(inst).ca] = map[string][]byte{"ca.crt": lastingCopy(t, mockAuthority(), h.now)}
	}
	if err := h.store.Update(inst); err != nil {
		t.Fatal(err)
	}
}

const passSource = "proj-pass-source"

// addPassSource files the primary the replica streams from, with its authority's Secret and with logins that are not
// due, so the pass has nothing to do for it.
func (h *renewalHarness) addPassSource(t *testing.T) {
	t.Helper()
	source := &domain.DatabaseInstance{ProjectID: passSource, Namespace: "ns-" + passSource, DBType: domain.PostgreSQL,
		DeploymentMode: domain.ModeK8s, Status: string(domain.StatusActive), Infra: domain.NewInfraNames(passSource)}
	if err := h.store.Create(source); err != nil {
		t.Fatal(err)
	}
	h.kube.Secrets[source.Namespace+"/"+source.Infra.PostgresCASecret()] = k8s.MockClusterCA()
	h.fileLogins(t, passSource, h.now.Add(tenantcert.Validity))
}

// fileLogins files the platform's logins of a project with certificates issued at the given moment.
func (h *renewalHarness) fileLogins(t *testing.T, projectID string, at time.Time) {
	t.Helper()
	filePlatformLogins(t, h.vault, projectID, at)
}

func filePlatformLogins(t *testing.T, vault *fakeVault, projectID string, at time.Time) {
	t.Helper()
	for _, role := range tenantcert.PlatformRoles {
		material, err := tenantcert.Issue(mockAuthority(), role, at)
		if err != nil {
			t.Fatal(err)
		}
		vault.data[vaultCredentialPath(projectID, role)] = material.AddTo(map[string]string{"username": role, "password": "pw"})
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
