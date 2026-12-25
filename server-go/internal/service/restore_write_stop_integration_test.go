//go:build integration

package service

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// EXC-1219 on real engines: rows written while a restore runs, the restore
// made to fail after the database was replaced, and every acknowledged row
// counted afterwards.

func TestAFailedInPlaceRestoreKeepsTheRowsWrittenDuringIt_Postgres(t *testing.T) {
	for _, documentDB := range []bool{false, true} {
		t.Run(fmt.Sprintf("documentdb=%v", documentDB), func(t *testing.T) { failedPostgresRestoreKeepsRows(t, documentDB, false) })
	}
}

// A restore that fails before the database it built has an archive is put back all the same.
func TestARestoreThatFailedBeforeItsArchiveExistsGoesBack_Postgres(t *testing.T) {
	for _, documentDB := range []bool{false, true} {
		t.Run(fmt.Sprintf("documentdb=%v", documentDB), func(t *testing.T) { failedPostgresRestoreKeepsRows(t, documentDB, true) })
	}
}

// failsBeforeItsArchiveOnce is a real engine on which the first restored database is not given its WAL archive.
type failsBeforeItsArchiveOnce struct {
	*provisioner.RealDockerClient
	failed atomic.Bool
}

func (f *failsBeforeItsArchiveOnce) CopyToContainer(ctx context.Context, container, dstPath string, content io.Reader) error {
	raw, err := io.ReadAll(content)
	if err != nil {
		return err
	}
	header, err := tar.NewReader(bytes.NewReader(raw)).Next()
	archive := err == nil && strings.TrimSuffix(header.Name, "/") == path.Base(provisioner.WALArchiveDir)
	if archive && f.failed.CompareAndSwap(false, true) {
		return errors.New("made to fail before the archive exists")
	}
	return f.RealDockerClient.CopyToContainer(ctx, container, dstPath, bytes.NewReader(raw))
}

func failedPostgresRestoreKeepsRows(t *testing.T, documentDB, beforeItsArchive bool) {
	docker, err := provisioner.NewRealDockerClient(provisioner.DockerClientOptions{})
	if err != nil {
		t.Skipf("no docker daemon available: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Minute)
	defer cancel()
	project := fmt.Sprintf("it-ws-%d", time.Now().UnixNano()%1_000_000)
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
	if documentDB {
		database = config.DocumentDBDatabase
	}
	psql := func(container, user, statement string) (string, error) {
		return docker.ExecInContainerStdin(ctx, container, []string{"psql", "-U", user, "-d", database, "-tAqX", "-v", "ON_ERROR_STOP=1", "-f", "-"}, statement)
	}
	setup := "CREATE TABLE written (id int PRIMARY KEY); GRANT ALL ON written TO " + result.Username + ";"
	if documentDB {
		setup = `SELECT documentdb_api.create_collection('shop', 'written'); GRANT documentdb_admin_role TO ` + result.Username + `;`
	}
	if out, err := psql(result.Namespace, "postgres", setup); err != nil {
		t.Fatalf("setup: %v: %s", err, out)
	}

	world, restorer := newInPlaceWorld(t, &domain.DatabaseInstance{ProjectID: project, OrgID: "org", DBType: domain.PostgreSQL,
		DeploymentMode: domain.ModeDocker, Tier: domain.Standard, Status: string(domain.StatusActive), Namespace: result.Namespace,
		DatabaseName: result.DatabaseName, Username: result.Username, PostgresVersion: "17", DocumentDB: documentDB,
		StorageSize: "50Gi", BackupEnabled: boolPtr(true)})
	client := newRealDockerRunnerForTest(t)
	adapter := NewDockerBackupAdapter(DockerBackupAdapterConfig{Runner: client, Uploader: newFakeS3Uploader(),
		Records: &fakeBackupRecordStore{}, Bucket: "it", Instances: world.instances})
	adapter.SetDockerClient(docker)
	adapter.SetStreamer(NewDockerStreamer(docker.RawClient()))
	adapter.SetRestorePlanSource(&fakeRestorePlans{plan: RestorePlan{Tier: domain.Standard, Config: plan}})

	run := restoreRun{cluster: adapter, project: &domain.DatabaseInstance{ProjectID: project}}
	run.container = func() string { return provisioner.DatabaseContainerName(project) }
	// The customer's own login, over TCP as every client outside the server.
	customer := func(container, statement string) (string, error) {
		return docker.ExecInContainerStdin(ctx, container, []string{"env", "PGPASSWORD=" + result.Password, "psql", "-h", "127.0.0.1",
			"-U", result.Username, "-d", database, "-tAqX", "-v", "ON_ERROR_STOP=1", "-f", "-"}, statement)
	}
	run.insert = postgresInsert(documentDB, customer)
	run.stored = postgresStored(t, documentDB, func(container, statement string) (string, error) {
		return psql(container, "postgres", statement)
	})
	run.session = func() error {
		first, last := "INSERT INTO written VALUES (900001);", "INSERT INTO written VALUES (900002);"
		if documentDB {
			first = `SELECT documentdb_api.insert_one('shop', 'written', '{"_id": 900001}');`
			last = `SELECT documentdb_api.insert_one('shop', 'written', '{"_id": 900002}');`
		}
		_, err := customer(provisioner.DatabaseContainerName(project), first+"\nSELECT pg_sleep(600);\n"+last)
		return err
	}
	run.whileStopped = closedPostgresCheck(t, run)
	jobs := func() {
		if documentDB {
			requireNoCustomerJobs(t, run.container(), result.Username, result.Password, func(container string, args []string, statement string) (string, error) {
				return docker.ExecInContainerStdin(ctx, container, args, statement)
			})
		}
	}
	jobs()
	run.openCopy = func(ctx context.Context, source *domain.DatabaseInstance, backupID string) string {
		copyID := fmt.Sprintf("%s-copy%d", project, time.Now().UnixNano()%100_000)
		t.Cleanup(func() {
			_ = docker.RemoveContainer(context.Background(), provisioner.DocumentDBGatewayName(copyID))
			_ = prov.Deprovision(context.Background(), provisioner.DatabaseContainerName(copyID), copyID)
		})
		adapter.SetProjectRegistrar(&fakeRegistrar{store: world.instances})
		adapter.SetDatabaseProbe(alwaysAnswers{})
		if _, err := adapter.Restore(ctx, source, domain.RestoreRequest{BackupID: backupID, TargetProjectID: copyID, NewProjectName: "saved-copy"}); err != nil {
			t.Fatalf("open the copy %s: %v", backupID, err)
		}
		return provisioner.DatabaseContainerName(copyID)
	}
	if beforeItsArchive {
		early := &failsBeforeItsArchiveOnce{RealDockerClient: docker}
		adapter.SetDockerClient(early)
		run.openCopy, run.reached = nil, early.failed.Load
	}
	runFailedRestore(ctx, t, world, restorer, run)
	// And on the database the restore built.
	jobs()
}

type containerSession func(container, statement string) (string, error)

// asExtendedJSON has a DocumentDB session print documents as extended JSON, not as the bytes.
const asExtendedJSON = "SET documentdb_core.bsonUseEJson = true;\n"

func postgresInsert(documentDB bool, customer containerSession) func(string, int) error {
	return func(container string, id int) error {
		statement := fmt.Sprintf("INSERT INTO written VALUES (%d);", id)
		if documentDB {
			statement = asExtendedJSON + fmt.Sprintf(`SELECT documentdb_api.insert_one('shop', 'written', '{"_id": %d}');`, id)
		}
		out, err := customer(container, statement)
		if err != nil {
			return fmt.Errorf("%w: %s", err, strings.TrimSpace(out))
		}
		if documentDB && !strings.Contains(out, `"n" : { "$numberInt" : "1" }`) {
			return fmt.Errorf("not inserted: %s", out)
		}
		return nil
	}
}

func postgresStored(t *testing.T, documentDB bool, admin containerSession) func(string) map[int]bool {
	return func(container string) map[int]bool {
		query := "SELECT id FROM written;"
		if documentDB {
			query = asExtendedJSON + `SELECT (regexp_match(document::text, '"_id" : \{ "\$numberInt" : "([0-9]+)"'))[1] FROM documentdb_api.collection('shop', 'written');`
		}
		out, err := admin(container, query)
		if err != nil {
			t.Fatalf("read the rows: %v: %s", err, out)
		}
		return storedIDs(out)
	}
}

// closedPostgresCheck looks at the closed database: no new session gets in.
func closedPostgresCheck(t *testing.T, run restoreRun) func() {
	return func() {
		err := run.insert(run.container(), 800001)
		if err == nil || !strings.Contains(err.Error(), "pg_hba.conf rejects") {
			t.Errorf("a new session got in with the database closed: %v", err)
		} else {
			t.Logf("a writer reads: %v", err)
		}
	}
}

// documentDBJobs are the jobs DocumentDB itself schedules. The write stop leaves jobs running (see
// postgres_write_stop.go): none of these writes a row a customer was told is stored.
var documentDBJobs = []string{"documentdb_cursor_cleanup_task", "documentdb_index_build_task_1",
	"documentdb_index_build_task_2", "documentdb_ttl_task"}

// requireNoCustomerJobs: the database runs DocumentDB's own jobs alone, and no login a customer gets can add one.
// The owner reaches SQL and is refused the job. A Mongo user of either kind never reaches SQL from the network.
func requireNoCustomerJobs(t *testing.T, container, ownerName, ownerPassword string, exec func(container string, args []string, statement string) (string, error)) {
	t.Helper()
	admin := func(statement string) string {
		out, err := exec(container, []string{"psql", "-U", "postgres", "-d", config.DocumentDBDatabase, "-tAqX", "-v", "ON_ERROR_STOP=1", "-f", "-"}, statement)
		if err != nil {
			t.Fatalf("%s: %v: %s", statement, err, out)
		}
		return strings.TrimSpace(out)
	}
	// From the container's own network address, as every client outside it comes in.
	schedule := func(name, password string) (string, error) {
		return exec(container, []string{"sh", "-c", `PGPASSWORD="$1" exec psql -h "$(hostname -i | cut -d' ' -f1)" -U "$2" -d "$3" -tAqX -v ON_ERROR_STOP=1 -f -`,
			"sh", password, name, config.DocumentDBDatabase}, "SELECT cron.schedule('customer-job', '0 3 1 1 *', 'SELECT 1');")
	}
	refused := func(name, password, why string) {
		if out, err := schedule(name, password); err == nil || !strings.Contains(out+err.Error(), why) {
			t.Errorf("%s was not refused with %q, see postgres_write_stop.go on jobs: %v %s", name, why, err, out)
		}
	}
	refused(ownerName, ownerPassword, "permission denied")
	for _, role := range []MongoUserRole{MongoRoleReadWrite, MongoRoleRead} {
		name := "jobs_" + strings.ToLower(string(role))
		grants := append([]string{config.DocumentDBMongoUsersGroup}, role.documentDBGrants()...)
		admin(fmt.Sprintf("DROP ROLE IF EXISTS %s; CREATE ROLE %s LOGIN PASSWORD 'jobs-pw'; GRANT %s TO %s;",
			name, name, strings.Join(grants, ", "), name))
		refused(name, "jobs-pw", "pg_hba.conf rejects")
	}
	if jobs := strings.Fields(admin("SELECT jobname FROM cron.job ORDER BY jobname;")); !slices.Equal(jobs, documentDBJobs) {
		t.Errorf("the jobs inside a DocumentDB database are now %v, not %v: see whether a new one writes rows a customer was told "+
			"are stored, which a restore's write stop does not stop (postgres_write_stop.go)", jobs, documentDBJobs)
	}
}

func TestAFailedInPlaceRestoreKeepsTheRowsWrittenDuringIt_MySQL(t *testing.T) {
	docker, err := provisioner.NewRealDockerClient(provisioner.DockerClientOptions{})
	if err != nil {
		t.Skipf("no docker daemon available: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Minute)
	defer cancel()
	project := fmt.Sprintf("it-wsm-%d", time.Now().UnixNano()%1_000_000)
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

	container := provisioner.MySQLContainerName(project)
	// Over TCP as the customer's login, which offline mode refuses.
	customer := func(statement string) (string, error) {
		return docker.ExecInContainerStdin(ctx, container, []string{"mysql", "-h127.0.0.1", "-u" + provisioner.MySQLUserApp, "-p" + passwords.App,
			"--batch", "--skip-column-names", "shop"}, statement)
	}
	rootOf := func(name, statement string) (string, error) {
		return docker.ExecInContainerStdin(ctx, name, mysqlRootBatch(), statement)
	}
	root := func(statement string) (string, error) { return rootOf(container, statement) }
	if out, err := customer("CREATE TABLE written (id INT PRIMARY KEY);"); err != nil {
		t.Fatalf("setup: %v: %s", err, out)
	}
	// A login with more than any customer's: read_only would let it write.
	if out, err := root("CREATE USER 'boss'@'%' IDENTIFIED BY 'boss-pw'; GRANT SUPER, CONNECTION_ADMIN ON *.* TO 'boss'@'%'; GRANT ALL ON shop.* TO 'boss'@'%';"); err != nil {
		t.Fatalf("setup: %v: %s", err, out)
	}
	asBoss := func(statement string) (string, error) {
		return docker.ExecInContainerStdin(ctx, container, []string{"mysql", "-h127.0.0.1", "-uboss", "-pboss-pw",
			"--batch", "--skip-column-names", "shop"}, statement)
	}
	run := restoreRun{cluster: adapter, project: &domain.DatabaseInstance{ProjectID: project}}
	run.container = func() string { return container }
	run.insert = func(_ string, id int) error {
		out, err := customer(fmt.Sprintf("INSERT INTO written VALUES (%d);", id))
		if err != nil {
			return fmt.Errorf("%w: %s", err, strings.TrimSpace(out))
		}
		return nil
	}
	run.stored = func(name string) map[int]bool {
		out, err := rootOf(name, "SELECT id FROM shop.written;")
		if err != nil {
			t.Fatalf("read the rows: %v: %s", err, out)
		}
		return storedIDs(out)
	}
	run.session = func() error {
		_, err := customer("INSERT INTO written VALUES (900001);\nDO SLEEP(600);\nINSERT INTO written VALUES (900002);")
		return err
	}
	run.whileStopped = readOnlyMySQLCheck(t, customer, asBoss)
	run.openCopy = func(ctx context.Context, source *domain.DatabaseInstance, backupID string) string {
		copyID := fmt.Sprintf("%s-copy%d", project, time.Now().UnixNano()%100_000)
		t.Cleanup(func() { _ = mysqlProv.RemoveData(context.Background(), copyID) })
		adapter.SetProjectRegistrar(&fakeRegistrar{store: world.instances})
		adapter.SetDatabaseProbe(alwaysAnswers{})
		if _, err := adapter.Restore(ctx, source, domain.RestoreRequest{BackupID: backupID, TargetProjectID: copyID, NewProjectName: "saved-copy"}); err != nil {
			t.Fatalf("open the copy %s: %v", backupID, err)
		}
		return provisioner.MySQLContainerName(copyID)
	}
	runFailedRestore(ctx, t, world, restorer, run)
}

// readOnlyMySQLCheck looks at the database with writes stopped: nobody writes,
// reads go on.
func readOnlyMySQLCheck(t *testing.T, customer, boss func(string) (string, error)) func() {
	return func() {
		for who, send := range map[string]func(string) (string, error){"the customer": customer, "a SUPER login": boss} {
			out, err := send("INSERT INTO written VALUES (800001);")
			if err == nil || !strings.Contains(out+err.Error(), "read-only") {
				t.Errorf("%s wrote with writes stopped: %v %s", who, err, out)
			} else {
				t.Logf("%s reads: %s", who, strings.TrimSpace(out))
			}
		}
		if out, err := customer("SELECT count(*) FROM written;"); err != nil {
			t.Errorf("reads stopped too: %v %s", err, out)
		}
	}
}
