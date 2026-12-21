package service

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/tenantcert"
	"github.com/excalibase/provisioning-poc/internal/testutil/testca"
)

// EXC-1097: a promoted database admits the platform's roles by certificate only, signed by its own cluster's CA,
// so each needs a login of its own filed under the promoted project.

// seedOwnCA gives the replica's cluster a CA of its own and returns its certificate.
func (p *promotable) seedOwnCA(t *testing.T) testca.CA {
	t.Helper()
	ca := testca.New(t, "promoted")
	key, err := x509.MarshalPKCS8PrivateKey(ca.Key)
	if err != nil {
		t.Fatal(err)
	}
	p.kube.Secrets[p.replica.Namespace+"/"+p.replica.Infra.PostgresCASecret()] = map[string][]byte{
		"ca.crt": []byte(ca.PEM), "ca.key": pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key})}
	return ca
}

// sourceSignsInByCertificate files the source's platform logins the way registration does.
func (p *promotable) sourceSignsInByCertificate(t *testing.T) {
	t.Helper()
	for _, role := range tenantcert.PlatformRoles {
		p.vault.data[vaultCredentialPath(replicaSrcID, role)] = map[string]string{
			"host": "src-rw", "port": "5432", "database": "shop", "username": role, "password": "source-" + role,
			tenantcert.FieldCert: "source-cert", tenantcert.FieldKey: "source-key", tenantcert.FieldRootCert: "source-ca"}
	}
}

// requireOwnCertificateLogin fails unless the promoted project files a login for role that opens its own database.
func (p *promotable) requireOwnCertificateLogin(t *testing.T, role string, ca testca.CA) {
	t.Helper()
	record := p.vault.data[vaultCredentialPath(p.replica.ProjectID, role)]
	material, err := tenantcert.FromRecord(record)
	if err != nil {
		t.Errorf("%s: no certificate login is filed: %v", role, record)
		return
	}
	block, _ := pem.Decode([]byte(material.Cert))
	if block == nil {
		t.Errorf("%s: the certificate is not PEM", role)
		return
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Errorf("%s: %v", role, err)
		return
	}
	if cert.Subject.CommonName != role || cert.CheckSignatureFrom(ca.Cert) != nil || material.RootCert != ca.PEM {
		t.Errorf("%s: the certificate is for %q and not signed by the promoted cluster's CA", role, cert.Subject.CommonName)
	}
	if record["username"] != role || record["database"] != "shop" || record["host"] == "src-rw" || record["host"] == "" {
		t.Errorf("%s: the record does not point at the promoted database: %v", role, record["host"])
	}
	if record["password"] == "" || record["password"] == "source-"+role {
		t.Errorf("%s: the record needs a password of its own, the engine reads the field", role)
	}
}

func TestPromoteReplica_FilesACertificateLoginForEveryPlatformRole(t *testing.T) {
	cases := map[string]func(t *testing.T, p *promotable){
		"a source that signs them in by certificate": func(t *testing.T, p *promotable) { p.sourceSignsInByCertificate(t) },
		// The promoted cluster's pg_hba is rendered anew and admits these roles by certificate only.
		"a source that files passwords": func(_ *testing.T, p *promotable) {
			for _, role := range tenantcert.PlatformRoles {
				p.vault.data[vaultCredentialPath(replicaSrcID, role)] = map[string]string{"username": role, "password": "source-" + role}
			}
		},
	}
	for name, seed := range cases {
		t.Run(name, func(t *testing.T) {
			p := newPromotable(t)
			seed(t, p)
			ca := p.seedOwnCA(t)
			if _, err := p.promote(t); err != nil {
				t.Fatal(err)
			}
			for _, role := range tenantcert.PlatformRoles {
				p.requireOwnCertificateLogin(t, role, ca)
			}
		})
	}
}

// A role the source never filed may not exist in the database: nothing is filed or altered for it.
func TestPromoteReplica_FilesNoLoginForARoleTheSourceDoesNotFile(t *testing.T) {
	p := newPromotable(t)
	delete(p.vault.data, vaultCredentialPath(replicaSrcID, roleWatcher))
	if _, err := p.promote(t); err != nil {
		t.Fatal(err)
	}
	if record, filed := p.vault.data[vaultCredentialPath(p.replica.ProjectID, roleWatcher)]; filed {
		t.Errorf("a watcher login was filed for a source that has none: %v", record["username"])
	}
}

// Promotion is resumable: a login already filed for this cluster's CA is left as it is.
func TestPromoteReplica_RunTwiceFilesEachCertificateLoginOnce(t *testing.T) {
	p := newPromotable(t)
	p.sourceSignsInByCertificate(t)
	p.seedOwnCA(t)
	promoted := promotedView(p.replica)
	promoted.DatabaseName = "shop"
	if err := p.svc.ensureOwnerSecret(context.Background(), promoted, p.source); err != nil {
		t.Fatal(err)
	}
	if err := p.svc.issuePromotedCredentials(context.Background(), promoted, p.source); err != nil {
		t.Fatal(err)
	}
	first := p.vault.data[vaultCredentialPath(promoted.ProjectID, roleApp)][tenantcert.FieldCert]
	p.kube.ExecStdin = nil
	if err := p.svc.issuePromotedCredentials(context.Background(), promoted, p.source); err != nil {
		t.Fatal(err)
	}
	if again := p.vault.data[vaultCredentialPath(promoted.ProjectID, roleApp)][tenantcert.FieldCert]; first == "" || again != first {
		t.Error("the second run filed another certificate")
	}
	// A new CA, as a rebuilt cluster has, makes the filed one useless: it is filed again.
	ca := p.seedOwnCA(t)
	if err := p.svc.issuePromotedCredentials(context.Background(), promoted, p.source); err != nil {
		t.Fatal(err)
	}
	p.requireOwnCertificateLogin(t, roleApp, ca)
}

func TestPromoteReplica_AClusterWithNoCALeavesThePromotionUnfinished(t *testing.T) {
	p := newPromotable(t)
	p.kube.NoClusterCA = true
	_, err := p.promote(t)
	if !errors.Is(err, ErrPromotionUnfinished) {
		t.Fatalf("err %v", err)
	}
	if stored, _ := p.svc.store.FindByProjectID(p.replica.ProjectID); !stored.IsReadReplica() {
		t.Error("the row flipped with no login filed")
	}
}

// A project promoted before the fix holds no certificate login: the reconcile files the ones that are missing.
func TestReconcileProjectRoles_FilesAMissingCertificateLogin(t *testing.T) {
	h := newRotationHarness(t)
	h.seedPreSchedulerCluster(t)
	h.fileRuntimeLogin()
	h.svc.ReconcileProjectRoles(context.Background())
	for _, role := range []string{roleApp, roleAuthAdmin, roleWatcher} {
		delete(h.vault.data, vaultCredentialPath(rotProject, role))
	}
	scheduler := h.vault.data[rotSchedulerCurrent][tenantcert.FieldCert]
	h.kube.ExecStdin = nil

	report := h.svc.ReconcileProjectRoles(context.Background())
	if report.Reconciled != 1 || len(report.Failed) != 0 {
		t.Fatalf("report = %+v", report)
	}
	for _, role := range []string{roleApp, roleAuthAdmin, roleWatcher} {
		record := h.vault.data[vaultCredentialPath(rotProject, role)]
		if _, err := tenantcert.FromRecord(record); err != nil || record["username"] != role || record["password"] == "" {
			t.Errorf("%s: no certificate login was filed: %v", role, err)
		}
	}
	if h.vault.data[rotSchedulerCurrent][tenantcert.FieldCert] != scheduler {
		t.Error("a login that was there was filed again")
	}
	if len(h.kube.ExecStdin) != 1 {
		t.Fatalf("scripts = %d", len(h.kube.ExecStdin))
	}
	for _, role := range []string{roleApp, roleAuthAdmin, roleWatcher} {
		if !strings.Contains(h.kube.ExecStdin[0], "format('ALTER ROLE %I WITH LOGIN PASSWORD %L', "+sqlTextLiteral(role)+",") {
			t.Errorf("%s: the database was not given the filed password", role)
		}
	}
}

// A resume, an in-place restore and a major upgrade all restart replication, which signs the watcher in with the
// login filed for it: without one a promoted project stayed RESUMING with its public endpoint gone.
func TestPromoteReplica_ThePromotedProjectCanRestartItsReplication(t *testing.T) {
	p := newPromotable(t)
	p.sourceSignsInByCertificate(t)
	p.seedOwnCA(t)
	promoted, err := p.promote(t)
	if err != nil {
		t.Fatal(err)
	}
	pg := provisioner.NewPostgreSQLProvisioner(p.kube, "/charts/excalibase-watcher")
	pg.SetWatcherImage("excalibase/excalibase-watcher-go:1.0.0")
	p.svc.factory = provisioner.NewFactory(pg)
	p.svc.SetNatsCredentialMinter(NewNatsCredentialMinter(newFakeNatsCredStore()))
	if err := p.svc.RestartReplication(context.Background(), promoted); err != nil {
		t.Fatalf("restart replication: %v", err)
	}
}
