//go:build integration

package service

import (
	"context"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/tenantcert"
)

// EXC-1122: the role reconcile and the certificate renewal against a real streaming standby, before and after
// it is promoted.

const passReplica = "replica-1122"

// standbyKube sends every exec to the standby on port 5433 of the test container and counts them.
type standbyKube struct {
	*k8s.MockClient
	pg    *rolePostgres
	execs int
}

func (k *standbyKube) ExecInPod(_ context.Context, _, _, _ string, cmd []string) (string, error) {
	return k.run(cmd, "")
}

func (k *standbyKube) ExecInPodStdin(_ context.Context, _, _, _ string, cmd []string, stdin string) (string, error) {
	return k.run(cmd, stdin)
}

func (k *standbyKube) run(cmd []string, stdin string) (string, error) {
	k.execs++
	// The service's own exec path: it streams stdin, so a registration script of any size arrives.
	return k.pg.execer()(context.Background(), append([]string{"env", "PGPORT=5433"}, cmd...), stdin)
}

type standbyCase struct {
	store   *storage.FileSystemStore
	vault   *fakeVault
	kube    *standbyKube
	svc     *ProvisioningService
	now     time.Time
	renewer *RoleCertificateRenewer
}

// newStandbyCase is a read replica as its build leaves it: a running standby of a registered primary, a
// READ_REPLICA row, the read-only login as its one credential filed, and a lasting copy of its source's authority.
func newStandbyCase(t *testing.T) *standbyCase {
	t.Helper()
	// Its own server: the standby is a second one inside the container, and it keeps running.
	primary := newPlatformSchemaCaseOn(t, startRolePostgres(t))
	primary.register(t)
	primary.pg.startStandby(t)

	store, err := storage.NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	row := &domain.DatabaseInstance{
		ProjectID: passReplica, OrgID: "org1", Namespace: "ns-replica", Infra: domain.NewInfraNames(passReplica),
		DBType: domain.PostgreSQL, DeploymentMode: domain.ModeK8s, Status: string(domain.StatusActive),
		DatabaseName: "app", Username: roleReader, Kind: domain.KindReadReplica, SourceProjectID: "source-1122",
	}
	if err := store.Create(row); err != nil {
		t.Fatal(err)
	}
	c := &standbyCase{store: store, vault: newFakeVault(), kube: &standbyKube{MockClient: k8s.NewMockClient(), pg: primary.pg}, now: time.Now()}
	c.vault.data[vaultCredentialPath(passReplica, roleReader)] = map[string]string{"username": roleReader, "password": "Reader-1122"}
	c.seedCluster(t, row)
	c.seedSource(t, row)
	c.svc = NewProvisioningService(store, nil, c.kube)
	c.svc.SetVault(c.vault)
	c.renewer = NewRoleCertificateRenewer(RoleCertificateRenewerConfig{
		Instances: store, Kube: c.kube, Vault: c.vault, Now: func() time.Time { return c.now },
		HoldProject: func(_ context.Context, id string) (*domain.DatabaseInstance, func(), error) {
			inst, err := store.FindByProjectID(id)
			return inst, func() {}, err
		},
		RestartReplication: func(context.Context, *domain.DatabaseInstance) error { return nil },
	})
	return c
}

func (c *standbyCase) seedCluster(t *testing.T, row *domain.DatabaseInstance) {
	t.Helper()
	cluster := &unstructured.Unstructured{Object: map[string]interface{}{}}
	cluster.SetName(row.Infra.PostgresCluster())
	cluster.SetNamespace(row.Namespace)
	if err := unstructured.SetNestedSlice(cluster.Object, []interface{}{"hostssl all app all scram-sha-256"}, "spec", "postgresql", "pg_hba"); err != nil {
		t.Fatal(err)
	}
	if err := unstructured.SetNestedField(cluster.Object, row.Infra.PostgresPrimaryPod(), "status", "currentPrimary"); err != nil {
		t.Fatal(err)
	}
	c.kube.CRDs[row.Namespace+"/"+row.Infra.PostgresCluster()] = cluster
}

// seedSource files the primary the replica streams from: a replica's source stays in the store as long as the
// replica does. It is paused, so the reconcile leaves it and only the replica's database could be reached, and its
// logins are not due at either renewal.
func (c *standbyCase) seedSource(t *testing.T, replica *domain.DatabaseInstance) {
	t.Helper()
	source := &domain.DatabaseInstance{ProjectID: replica.SourceProjectID, OrgID: replica.OrgID, Namespace: "ns-source",
		Infra: domain.NewInfraNames(replica.SourceProjectID), DBType: domain.PostgreSQL, DeploymentMode: domain.ModeK8s,
		Status: string(domain.StatusPaused)}
	if err := c.store.Create(source); err != nil {
		t.Fatal(err)
	}
	c.kube.Secrets[source.Namespace+"/"+source.Infra.PostgresCASecret()] = k8s.MockClusterCA()
	c.kube.Secrets[replica.Namespace+"/"+replicaSecretsOf(replica).ca] = map[string][]byte{cnpgCAKey: lastingCopy(t, mockAuthority(), c.now)}
	filePlatformLogins(t, c.vault, source.ProjectID, c.now.Add(tenantcert.Validity))
}

// promote does what a finished promotion does to the two things the passes read: the database leaves recovery
// and the row becomes a primary that signs in as the source's owner.
func (c *standbyCase) promote(t *testing.T) {
	t.Helper()
	c.kube.pg.mustRun(t, []string{"su-exec", "postgres", "pg_ctl", "-D", "/tmp/standby", "-w", "promote"}, "")
	row, err := c.store.FindByProjectID(passReplica)
	if err != nil {
		t.Fatal(err)
	}
	row.Kind, row.SourceProjectID, row.Username = domain.KindPrimary, "", customerOwner
	if err := c.store.Update(row); err != nil {
		t.Fatal(err)
	}
}

func TestPlatformPasses_LeaveAStandbyAloneAndReachItOncePromoted(t *testing.T) {
	c := newStandbyCase(t)
	ctx := context.Background()

	if report := c.svc.ReconcileProjectRoles(ctx); report.Reconciled != 0 || len(report.Failed) != 0 {
		t.Errorf("reconcile of an unpromoted replica: %+v", report)
	}
	if report := c.renewer.RenewDue(ctx); report.Renewed != 0 || len(report.Failed) != 0 {
		t.Errorf("renewal of an unpromoted replica: %+v", report)
	}
	if c.kube.execs != 0 {
		t.Errorf("the replica's database was reached %d time(s)", c.kube.execs)
	}

	c.promote(t)
	if report := c.svc.ReconcileProjectRoles(ctx); report.Reconciled != 1 || len(report.Failed) != 0 {
		t.Fatalf("reconcile of the promoted database: %+v", report)
	}
	c.now = c.now.Add(tenantcert.Validity - tenantcert.RenewBefore + time.Hour)
	if report := c.renewer.RenewDue(ctx); report.Renewed != 1 || len(report.Failed) != 0 {
		t.Fatalf("renewal of the promoted database: %+v", report)
	}
}
