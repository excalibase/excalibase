//go:build integration

package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// EXC-1292 on real engines: a key revoked after the restore point stays revoked after a restore in place, and a
// new key does not take the number of a key the restore removed.

// accessReal is the fake project side with the real step that applies the revoked keys.
type accessReal struct {
	*inPlaceWorld
	svc *ProvisioningService
	// cameBack is what the restored database held before the step ran.
	cameBack func()
	// failOnce fails the step of one replaced database, which puts the one before back.
	failOnce bool
}

func (a *accessReal) ReapplyAccess(ctx context.Context, inst *domain.DatabaseInstance) error {
	if a.failOnce {
		a.failOnce = false
		return errors.New("down")
	}
	a.cameBack()
	return a.svc.reapplyKeyRevokes(ctx, inst)
}

type keyedDatabase struct {
	projectID string
	// sql runs a statement on the project's auth tables and answers the printed rows.
	sql func(statement string) string
	// live counts the unrevoked keys with a number.
	live, addKey, revoke, counter func(id int) string
	// network answers what a login over the network is told; nil leaves it unasked.
	network func() string
	// dropTable and makeTable take the key table away and bring it back empty, numbering from 1.
	dropTable, makeTable, addLaterKey string
	// dropAuth takes away everything sign-in made.
	dropAuth string
}

func restoreKeepsRevokes(ctx context.Context, t *testing.T, world *inPlaceWorld, restorer *InPlaceRestore,
	svc *ProvisioningService, cluster InPlaceCluster, db keyedDatabase) {
	t.Helper()
	record := &fakeRevocations{highest: 3}
	svc.SetKeyRevocations(record)
	project, err := world.instances.FindByProjectID(db.projectID)
	if err != nil {
		t.Fatal(err)
	}
	db.sql(db.addKey(1))
	db.sql(db.addKey(2))
	backup, err := cluster.TakeSafetyBackup(ctx, project)
	if err != nil {
		t.Fatalf("the backup to go back to: %v", err)
	}
	// After the backup: a third key is made, and the first and third are revoked.
	db.sql(db.addKey(3))
	for _, id := range []int{1, 3} {
		db.sql(db.revoke(id))
		record.rows = append(record.rows, domain.RevokedAPIKey{ProjectID: project.ProjectID, KeyID: int64(id), RevokedAt: time.Now().UTC()})
	}
	beforeStep := ""
	restorer.projects = &accessReal{inPlaceWorld: world, svc: svc, cameBack: func() {
		beforeStep = db.sql(db.live(1))
		db.turnsTheNetworkAway(t)
	}}
	if err := restorer.Restore(ctx, cluster, project.ProjectID, domain.RestoreRequest{BackupID: backup}); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if beforeStep != "1" {
		t.Fatalf("the restored database held %q live rows of key 1 before the step: the backup is not from before the revoke", beforeStep)
	}
	if got := db.sql(db.live(1)); got != "0" {
		t.Errorf("key 1 is live again (%s)", got)
	}
	if got := db.sql(db.live(2)); got != "1" {
		t.Errorf("key 2 was not revoked and is not live (%s)", got)
	}
	db.sql(db.addKey(0))
	if got := db.sql(db.counter(0)); got != "4" {
		t.Errorf("the next key took number %s, want 4", got)
	}
	if len(record.recorded) != 1 || record.recorded[0].KeyID != 1 {
		t.Errorf("listed from the restore: %+v", record.recorded)
	}
	// The restore may have replaced the container the row names.
	if project, err = world.instances.FindByProjectID(db.projectID); err != nil {
		t.Fatal(err)
	}
	laterKeysSurvive(ctx, t, svc, project, record, db)
	restoreEndsSignIns(ctx, t, world, restorer, svc, cluster, db)
}

// turnsTheNetworkAway: the database just restored takes no login over the network, whatever the password.
func (db keyedDatabase) turnsTheNetworkAway(t *testing.T) {
	t.Helper()
	if db.network == nil {
		return
	}
	if got := db.network(); !strings.Contains(got, "pg_hba.conf rejects connection") {
		t.Errorf("a login over the network before the access is put back was told: %s", got)
	}
}

// laterKeysSurvive: a database restored to before it had a key table gets one later, numbering from 1 again, while
// the record keeps the old numbers. A key made after the revoke is left alone by every later restore.
func laterKeysSurvive(ctx context.Context, t *testing.T, svc *ProvisioningService, project *domain.DatabaseInstance,
	record *fakeRevocations, db keyedDatabase) {
	t.Helper()
	listed := len(record.recorded)
	db.sql(db.dropTable)
	if err := svc.reapplyKeyRevokes(ctx, project); err != nil {
		t.Fatalf("with no key table yet: %v", err)
	}
	db.sql(db.makeTable)
	// Stands for a key made well after the revoke of number 1.
	db.sql(db.addLaterKey)
	for range 2 {
		if err := svc.reapplyKeyRevokes(ctx, project); err != nil {
			t.Fatalf("the next restore: %v", err)
		}
		if got := db.sql(db.live(1)); got != "1" {
			t.Fatalf("a key made after the revoke of its number is revoked (%s live)", got)
		}
	}
	if len(record.recorded) != listed {
		t.Errorf("listed again: %+v", record.recorded[listed:])
	}
}

func TestARestoreInPlaceKeepsRevokedKeysRevoked_Postgres(t *testing.T) {
	for _, documentDB := range []bool{false, true} {
		t.Run(fmt.Sprintf("documentdb=%v", documentDB), func(t *testing.T) { postgresRestoreKeepsRevokes(t, documentDB) })
	}
}

func postgresRestoreKeepsRevokes(t *testing.T, documentDB bool) {
	docker, err := provisioner.NewRealDockerClient(provisioner.DockerClientOptions{})
	if err != nil {
		t.Skipf("no docker daemon available: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	project := fmt.Sprintf("it-rk-%d", time.Now().UnixNano()%1_000_000)
	prov := provisioner.NewDockerPostgreSQLProvisioner(docker)
	plan := config.TierConfig{Memory: "1Gi", CPU: "1", Instances: 1}
	t.Cleanup(func() {
		_ = prov.Deprovision(context.Background(), provisioner.DatabaseContainerName(project), project)
	})
	result, err := prov.Provision(ctx, domain.ProvisioningRequest{ProjectName: project, DBType: domain.PostgreSQL, PostgresVersion: "17",
		DocumentDB: documentDB, Backup: &domain.BackupSettings{Enabled: true}}, plan, func(domain.ProvisioningStage) {})
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	database := result.DatabaseName
	world, restorer := newInPlaceWorld(t, &domain.DatabaseInstance{ProjectID: project, OrgID: "org", DBType: domain.PostgreSQL,
		DeploymentMode: domain.ModeDocker, Tier: domain.Standard, Status: string(domain.StatusActive), Namespace: result.Namespace,
		DatabaseName: database, Username: result.Username, PostgresVersion: "17", DocumentDB: documentDB,
		StorageSize: "50Gi", BackupEnabled: boolPtr(true)})
	adapter := NewDockerBackupAdapter(DockerBackupAdapterConfig{Runner: newRealDockerRunnerForTest(t), Uploader: newFakeS3Uploader(),
		Records: &fakeBackupRecordStore{}, Bucket: "it", Instances: world.instances})
	adapter.SetDockerClient(docker)
	adapter.SetStreamer(NewDockerStreamer(docker.RawClient()))
	adapter.SetRestorePlanSource(&fakeRestorePlans{plan: RestorePlan{Tier: domain.Standard, Config: plan}})

	run := func(statement string) string {
		out, err := docker.ExecInContainerStdin(ctx, provisioner.DatabaseContainerName(project),
			[]string{"psql", "-U", "postgres", "-d", database, "-tAqX", "-v", "ON_ERROR_STOP=1", "-f", "-"}, statement)
		if err != nil {
			t.Fatalf("%s: %v: %s", statement, err, out)
		}
		return strings.TrimSpace(out)
	}
	run(sourceEndUserAuthSQL + "DELETE FROM auth.api_keys; ALTER SEQUENCE auth.api_keys_id_seq RESTART;")
	svc := NewProvisioningService(world.instances, provisioner.NewFactory(prov), nil)
	svc.SetDockerClient(docker)
	restoreKeepsRevokes(ctx, t, world, restorer, svc, adapter, keyedDatabase{
		projectID: project, sql: run,
		network: func() string {
			out, err := docker.ExecInContainerStdin(ctx, provisioner.DatabaseContainerName(project), []string{"sh", "-c",
				`PGPASSWORD=wrong exec psql -h "$(hostname -i | cut -d' ' -f1)" -U "$1" -d postgres -tAqX -f -`, "sh", result.Username}, "SELECT 1;")
			return fmt.Sprint(out, err)
		},
		addKey: func(id int) string {
			return "INSERT INTO auth.api_keys (key_hash, key_prefix, key_type) VALUES (md5(random()::text), 'esk', 'secret');"
		},
		revoke: func(id int) string {
			return fmt.Sprintf("UPDATE auth.api_keys SET revoked_at = now() WHERE id = %d;", id)
		},
		live: func(id int) string {
			return fmt.Sprintf("SELECT count(*) FROM auth.api_keys WHERE id = %d AND revoked_at IS NULL;", id)
		},
		counter:     func(int) string { return "SELECT max(id) FROM auth.api_keys;" },
		dropAuth:    "DROP SCHEMA auth CASCADE;",
		dropTable:   "ALTER TABLE auth.api_keys RENAME TO api_keys_aside; ALTER SEQUENCE auth.api_keys_id_seq RENAME TO api_keys_aside_seq;",
		makeTable:   "CREATE TABLE auth.api_keys (id BIGSERIAL PRIMARY KEY, key_hash VARCHAR(64), key_prefix VARCHAR(24), key_type VARCHAR(16), created_at TIMESTAMPTZ NOT NULL DEFAULT now(), revoked_at TIMESTAMPTZ);",
		addLaterKey: "INSERT INTO auth.api_keys (key_hash, key_prefix, key_type, created_at) VALUES (md5(random()::text), 'esk', 'secret', now() + interval '1 hour');",
	})
}

func TestARestoreInPlaceKeepsRevokedKeysRevoked_MySQL(t *testing.T) {
	docker, err := provisioner.NewRealDockerClient(provisioner.DockerClientOptions{})
	if err != nil {
		t.Skipf("no docker daemon available: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	project := fmt.Sprintf("it-rkm-%d", time.Now().UnixNano()%1_000_000)
	mysqlProv := provisioner.NewDockerMySQLProvisioner(docker)
	plan := config.TierConfig{Memory: "1Gi", CPU: "1", Instances: 1}
	t.Cleanup(func() { _ = mysqlProv.RemoveData(context.Background(), project) })
	result, err := mysqlProv.Provision(ctx, domain.ProvisioningRequest{ProjectName: project, DBType: domain.MySQL, DatabaseName: "shop"}, plan, func(domain.ProvisioningStage) {})
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	passwords := provisioner.MySQLPasswords{Admin: "Adm1n-" + project, App: "app-" + project, AuthAdmin: "auth-" + project, Watcher: "cdc-" + project}
	if err := mysqlProv.EnsurePlatformUsers(ctx, result.Namespace, project, "shop", passwords); err != nil {
		t.Fatalf("EnsurePlatformUsers: %v", err)
	}
	world, restorer := newInPlaceWorld(t, &domain.DatabaseInstance{ProjectID: project, OrgID: "org1", DBType: domain.MySQL,
		DeploymentMode: domain.ModeDocker, Tier: domain.Free, Status: string(domain.StatusActive), Namespace: result.Namespace,
		Host: result.Host, DatabaseName: "shop", MySQLVersion: config.DefaultMySQLVersion(), BackupEnabled: boolPtr(true)})
	adapter := NewHostMySQLBackupAdapter(HostMySQLBackupAdapterConfig{
		Docker: docker, MySQL: mysqlProv, Streamer: NewDockerStreamer(docker.RawClient()), Uploader: newFakeS3Uploader(),
		Records: &fakeBackupRecordStore{}, Bucket: "it", KeyPrefix: "backups/", Instances: world.instances,
	})
	adapter.SetRestorePlanSource(&fakeRestorePlans{plan: RestorePlan{Tier: domain.Free, Config: plan}})
	auth := hostMySQLAs(ctx, t, docker, result.Namespace, provisioner.MySQLUserAuthAdmin, passwords.AuthAdmin, provisioner.MySQLAuthDatabase)
	execAll(ctx, t, auth, sourceMySQLEndUserAuth...)
	execAll(ctx, t, auth, "DELETE FROM api_keys", "ALTER TABLE api_keys AUTO_INCREMENT = 1")
	_ = auth.Close()

	run := func(statement string) string {
		out, err := docker.ExecInContainerStdin(ctx, provisioner.MySQLContainerName(project), mysqlRootBatch(), statement)
		if err != nil {
			t.Fatalf("%s: %v: %s", statement, err, out)
		}
		return strings.TrimSpace(out)
	}
	svc := NewProvisioningService(world.instances, provisioner.NewFactory(mysqlProv), nil)
	restoreKeepsRevokes(ctx, t, world, restorer, svc, adapter, keyedDatabase{
		projectID: project, sql: run,
		addKey: func(int) string {
			return "INSERT INTO auth.api_keys (key_hash, key_prefix, key_type) VALUES (MD5(RAND()), 'esk', 'secret');"
		},
		revoke: func(id int) string {
			return fmt.Sprintf("UPDATE auth.api_keys SET revoked_at = UTC_TIMESTAMP(6) WHERE id = %d;", id)
		},
		live: func(id int) string {
			return fmt.Sprintf("SELECT COUNT(*) FROM auth.api_keys WHERE id = %d AND revoked_at IS NULL;", id)
		},
		counter:     func(int) string { return "SELECT MAX(id) FROM auth.api_keys;" },
		dropAuth:    "DROP DATABASE auth;",
		dropTable:   "DROP TABLE auth.api_keys;",
		makeTable:   "CREATE TABLE auth.api_keys (id BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY, key_hash VARCHAR(64), key_prefix VARCHAR(24), key_type VARCHAR(16), created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6), revoked_at DATETIME(6) NULL);",
		addLaterKey: "INSERT INTO auth.api_keys (key_hash, key_prefix, key_type, created_at) VALUES (MD5(RAND()), 'esk', 'secret', UTC_TIMESTAMP(6) + INTERVAL 1 HOUR);",
	})
}
