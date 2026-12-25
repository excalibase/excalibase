//go:build integration

package service

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// EXC-1293 on a real engine: after a restore in place the database's users are the ones on record, with the
// passwords and access on record, whatever the backup held.

type accessWhole struct {
	*inPlaceWorld
	svc *ProvisioningService
	// restored is told what the backup brought back, before the step runs.
	restored func()
}

func (a *accessWhole) ReapplyAccess(ctx context.Context, inst *domain.DatabaseInstance) error {
	a.restored()
	return a.svc.ReapplyAccess(ctx, inst)
}

func TestARestoreInPlaceMakesTheMongoUsersTheOnesOnRecord(t *testing.T) {
	docker, err := provisioner.NewRealDockerClient(provisioner.DockerClientOptions{})
	if err != nil {
		t.Skipf("no docker daemon available: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	project := fmt.Sprintf("it-mu-%d", time.Now().UnixNano()%1_000_000)
	prov := provisioner.NewDockerPostgreSQLProvisioner(docker)
	plan := config.TierConfig{Memory: "1Gi", CPU: "1", Instances: 1}
	t.Cleanup(func() {
		_ = prov.Deprovision(context.Background(), provisioner.DatabaseContainerName(project), project)
	})
	result, err := prov.Provision(ctx, domain.ProvisioningRequest{ProjectName: project, DBType: domain.PostgreSQL, PostgresVersion: "17",
		DocumentDB: true, Backup: &domain.BackupSettings{Enabled: true}}, plan, func(domain.ProvisioningStage) {})
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	world, restorer := newInPlaceWorld(t, &domain.DatabaseInstance{ProjectID: project, OrgID: "org", DBType: domain.PostgreSQL,
		DeploymentMode: domain.ModeDocker, Tier: domain.Standard, Status: string(domain.StatusActive), Namespace: result.Namespace,
		DatabaseName: result.DatabaseName, Username: result.Username, PostgresVersion: "17", DocumentDB: true,
		StorageSize: "50Gi", BackupEnabled: boolPtr(true)})
	adapter := NewDockerBackupAdapter(DockerBackupAdapterConfig{Runner: newRealDockerRunnerForTest(t), Uploader: newFakeS3Uploader(),
		Records: &fakeBackupRecordStore{}, Bucket: "it", Instances: world.instances})
	adapter.SetDockerClient(docker)
	adapter.SetStreamer(NewDockerStreamer(docker.RawClient()))
	adapter.SetRestorePlanSource(&fakeRestorePlans{plan: RestorePlan{Tier: domain.Standard, Config: plan}})
	svc := NewProvisioningService(world.instances, provisioner.NewFactory(prov), nil)
	svc.SetDockerClient(docker)
	svc.SetVault(newFakeVault())
	svc.SetKeyRevocations(&fakeRevocations{})

	container := provisioner.DatabaseContainerName(project)
	admin := func(statement string) string {
		out, err := docker.ExecInContainerStdin(ctx, container,
			[]string{"psql", "-U", "postgres", "-d", config.DocumentDBDatabase, "-tAqX", "-v", "ON_ERROR_STOP=1", "-f", "-"}, statement)
		if err != nil {
			t.Fatalf("%s: %v: %s", statement, err, out)
		}
		return strings.TrimSpace(out)
	}
	db := mongoRoles{admin: admin, signIn: func(password string) error {
		_, err := docker.ExecInContainerStdin(ctx, container, []string{"sh", "-c",
			`PGPASSWORD="$1" exec psql -h "$(hostname -i | cut -d' ' -f1)" -U it_probe -d postgres -tAqX -v ON_ERROR_STOP=1 -f -`,
			"sh", password}, "SELECT 1;")
		return err
	}}
	create := func(user string, role MongoUserRole) string {
		made, err := svc.CreateMongoUser(ctx, project, user, role)
		if err != nil {
			t.Fatalf("create %s: %v", user, err)
		}
		return made.Password
	}

	platform := platformLogins{t: t, svc: svc, docker: docker, world: world, project: project}
	platform.make(ctx)
	oldRotated := create("rotated", MongoRoleReadWrite)
	create("deleted", MongoRoleReadWrite)
	inst, err := world.instances.FindByProjectID(project)
	if err != nil {
		t.Fatal(err)
	}
	backup, err := adapter.TakeSafetyBackup(ctx, inst)
	if err != nil {
		t.Fatalf("the backup to go back to: %v", err)
	}
	atBackup := db.verifiers("rotated", DocBrowserLogin, domain.DocumentEngineLogin)
	rotated, err := svc.RotateMongoUser(ctx, project, "rotated")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteMongoUser(ctx, project, "deleted"); err != nil {
		t.Fatal(err)
	}
	later := create("later", MongoRoleRead)
	// Both platform logins get a new password after the restore point.
	browser, engine := platform.make(ctx)

	restorer.projects = &accessWhole{inPlaceWorld: world, svc: svc, restored: func() {
		// The control: before the step, the backup's users are what the database holds.
		db.holdsTheBackupsLogins(t, atBackup)
		// EXC-1293: the database opens, directly and through the gateway, after this step.
		if db.opens("rotated", oldRotated) {
			t.Error("the database took a login before it was opened")
		}
		if platform.signsIn(ctx, "rotated", oldRotated) {
			t.Error("the gateway took a login before the database was opened")
		}
	}}
	if err := restorer.Restore(ctx, adapter, project, domain.RestoreRequest{BackupID: backup}); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	db.holdsTheUsersOnRecord(t, oldRotated, rotated.Password, later)
	platform.serve(ctx, DocBrowserLogin, browser)
	platform.serve(ctx, domain.DocumentEngineLogin, engine)
	platform.serve(ctx, "rotated", rotated.Password)
}

type mongoRoles struct {
	admin func(statement string) string
	// signIn signs the throwaway login in over the container's own address, where a password is asked.
	signIn func(password string) error
}

// opens reports whether password matches what the database holds for user: a throwaway login takes the same
// stored verifier and signs in.
func (m mongoRoles) opens(user, password string) bool {
	verifier := m.admin("SELECT rolpassword FROM pg_authid WHERE rolname = '" + user + "';")
	m.admin("DROP ROLE IF EXISTS it_probe; CREATE ROLE it_probe LOGIN PASSWORD '" + verifier + "';")
	return m.signIn(password) == nil
}

func (m mongoRoles) exists(user string) bool {
	return m.admin("SELECT count(*) FROM pg_roles WHERE rolname = '"+user+"';") == "1"
}

// holdsTheBackupsLogins is the control: each login takes the backup's password and not today's.
func (m mongoRoles) verifiers(users ...string) map[string]string {
	held := map[string]string{}
	for _, user := range users {
		held[user] = m.admin("SELECT rolpassword FROM pg_authid WHERE rolname = '" + user + "';")
	}
	return held
}

func (m mongoRoles) holdsTheBackupsLogins(t *testing.T, atBackup map[string]string) {
	t.Helper()
	for user, was := range atBackup {
		if m.verifiers(user)[user] != was {
			t.Errorf("%s does not have the backup's password before the step: the test proves nothing", user)
		}
	}
	if !m.exists("deleted") || m.exists("later") {
		t.Error("the restored database does not hold the backup's users: the test proves nothing")
	}
}

func (m mongoRoles) holdsTheUsersOnRecord(t *testing.T, oldRotated, rotated, later string) {
	t.Helper()
	if !m.opens("rotated", rotated) || m.opens("rotated", oldRotated) {
		t.Error("the password on record is not the one the database takes")
	}
	if m.exists("deleted") {
		t.Error("a user that is not on record is in the database")
	}
	if !m.exists("later") || !m.opens("later", later) {
		t.Fatal("a user on record is missing")
	}
	got := m.admin("SELECT string_agg(g.rolname, ',' ORDER BY g.rolname) FROM pg_auth_members m JOIN pg_roles g ON g.oid = m.roleid " +
		"JOIN pg_roles u ON u.oid = m.member WHERE u.rolname = 'later';")
	if got != "documentdb_readonly_role,excalibase_mongo_users,pg_read_all_data" {
		t.Errorf("its access: %s", got)
	}
}

type platformLogins struct {
	t       *testing.T
	svc     *ProvisioningService
	docker  *provisioner.RealDockerClient
	world   *inPlaceWorld
	project string
}

func (p platformLogins) instance() *domain.DatabaseInstance {
	p.t.Helper()
	inst, err := p.world.instances.FindByProjectID(p.project)
	if err != nil {
		p.t.Fatal(err)
	}
	return inst
}

// make gives the document browser and the engine their logins, or new passwords, and files them.
func (p platformLogins) make(ctx context.Context) (browser, engine string) {
	p.t.Helper()
	inst := p.instance()
	browser = newMongoPassword()
	verifier, err := newScramVerifier(browser)
	if err != nil {
		p.t.Fatal(err)
	}
	statement := dropMongoUserSQL(DocBrowserLogin) + createMongoUserSQL(DocBrowserLogin, verifier, MongoRoleReadWrite)
	if err := p.svc.execMongoUserSQL(ctx, inst, inst.Namespace, statement); err != nil {
		p.t.Fatal(err)
	}
	if err := p.svc.vault.Put(docBrowserVaultPath(p.project), map[string]string{"username": DocBrowserLogin, "password": browser}); err != nil {
		p.t.Fatal(err)
	}
	if err := p.svc.createDocumentRecord(ctx, inst, inst.Namespace, documentTarget{}, "[]"); err != nil {
		p.t.Fatal(err)
	}
	record, err := p.svc.filedDocumentRecord(p.project)
	if err != nil {
		p.t.Fatal(err)
	}
	return browser, record[recordPasswordKey]
}

// signsIn reports whether the gateway takes the login, waiting only a few seconds for one.
func (p platformLogins) signsIn(ctx context.Context, username, password string) bool {
	p.t.Helper()
	return p.read(ctx, username, password, 8*time.Second) == nil
}

// serve signs in through the gateway as a Mongo client does, and reads a collection.
func (p platformLogins) serve(ctx context.Context, username, password string) {
	p.t.Helper()
	if err := p.read(ctx, username, password, time.Minute); err != nil {
		p.t.Errorf("%s is not served through the gateway: %v", username, err)
	}
}

func (p platformLogins) read(ctx context.Context, username, password string, wait time.Duration) error {
	p.t.Helper()
	inst := p.instance()
	state, err := p.docker.ContainerState(ctx, inst.Namespace)
	if err != nil {
		p.t.Fatal(err)
	}
	ca, err := provisioner.DocumentDBGatewayCA(ctx, p.docker, p.project)
	if err != nil {
		p.t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(ca)
	client, err := mongo.Connect(options.Client().
		SetHosts([]string{net.JoinHostPort("127.0.0.1", strconv.Itoa(state.HostPorts[strconv.Itoa(config.DocumentDBGatewayPort)]))}).
		SetDirect(true).
		SetAuth(options.Credential{AuthMechanism: "SCRAM-SHA-256", Username: username, Password: password}).
		SetTLSConfig(&tls.Config{RootCAs: roots, ServerName: "127.0.0.1", MinVersion: tls.VersionTLS12}).
		SetServerSelectionTimeout(wait))
	if err != nil {
		p.t.Fatal(err)
	}
	defer func() { _ = client.Disconnect(ctx) }()
	_, err = client.Database("shop").Collection("items").CountDocuments(ctx, bson.M{})
	return err
}
