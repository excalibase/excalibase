//go:build integration

package service

import (
	"context"
	"database/sql"
	"fmt"
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/mysqltls"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// EXC-592 on a real engine: a single host's MySQL project is backed up, then
// restored to a new project at a second between two writes, and in place to
// its first backup; logins come back with the dump.
//
// Run: go test -tags=integration ./internal/service/ -run TestHostMySQLBackup -v
func TestHostMySQLBackupRestoresToAPointAndInPlace(t *testing.T) {
	docker, err := provisioner.NewRealDockerClient(provisioner.DockerClientOptions{})
	if err != nil {
		t.Skipf("no docker daemon available: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	suffix := time.Now().UnixNano() % 1_000_000
	source, restoredID := fmt.Sprintf("it-mys-%d", suffix), fmt.Sprintf("it-myc-%d", suffix)
	mysqlProv := provisioner.NewDockerMySQLProvisioner(docker)
	plan := config.TierConfig{Memory: "1Gi", CPU: "1", Instances: 1}
	result, err := mysqlProv.Provision(ctx, domain.ProvisioningRequest{ProjectName: source, DBType: domain.MySQL, DatabaseName: "shop"}, plan, func(domain.ProvisioningStage) {})
	for _, project := range []string{source, restoredID} {
		t.Cleanup(func() { _ = mysqlProv.RemoveData(context.Background(), project) })
	}
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	passwords := provisioner.MySQLPasswords{Admin: "Adm1n-" + source, App: "app-" + source, AuthAdmin: "auth-" + source, Watcher: "cdc-" + source}
	if err := mysqlProv.EnsurePlatformUsers(ctx, result.Namespace, source, "shop", passwords); err != nil {
		t.Fatalf("EnsurePlatformUsers: %v", err)
	}
	inst := &domain.DatabaseInstance{ProjectID: source, OrgID: "org1", DBType: domain.MySQL, DeploymentMode: domain.ModeDocker,
		Tier: domain.Free, Namespace: result.Namespace, Host: result.Host, DatabaseName: "shop", MySQLVersion: config.DefaultMySQLVersion()}
	instances := emptyInstanceStore(t)
	if err := instances.Create(inst); err != nil {
		t.Fatal(err)
	}
	adapter := NewHostMySQLBackupAdapter(HostMySQLBackupAdapterConfig{
		Docker: docker, MySQL: mysqlProv, Streamer: NewDockerStreamer(docker.RawClient()), Uploader: newFakeS3Uploader(),
		Records: &fakeBackupRecordStore{}, Bucket: "it", KeyPrefix: "backups/", Instances: instances,
	})
	adapter.SetProjectRegistrar(&fakeRegistrar{store: instances})
	adapter.SetDatabaseProbe(alwaysAnswers{})
	adapter.SetRestorePlanSource(&fakeRestorePlans{plan: RestorePlan{Tier: domain.Free, Config: plan}})

	db := hostMySQL(ctx, t, docker, result.Namespace, passwords.Admin)
	execAll(ctx, t, db, "CREATE TABLE notes (id INT AUTO_INCREMENT PRIMARY KEY, body TEXT)", insertNotes(100))
	execAll(ctx, t, db, "CREATE PROCEDURE count_notes()\n"+routineText)
	if body := routineBody(ctx, t, docker, result.Namespace, passwords.Admin); body != routineText {
		t.Fatalf("stored routine body %q, want %q", body, routineText)
	}
	first, err := adapter.TriggerManual(ctx, inst)
	if err != nil {
		t.Fatalf("first backup: %v", err)
	}
	execAll(ctx, t, db, insertNotes(50))
	// A time is restored only once it is well after the backup.
	time.Sleep(storeClockSlack + 2*time.Second)
	point := time.Now().UTC().Truncate(time.Second)
	time.Sleep(1100 * time.Millisecond)
	execAll(ctx, t, db, insertNotes(50))
	_ = db.Close()
	if _, err := adapter.RunScheduled(ctx, inst); err != nil {
		t.Fatalf("second backup: %v", err)
	}

	restored, err := adapter.Restore(ctx, inst, domain.RestoreRequest{NewProjectName: restoredID, TargetProjectID: restoredID, TargetTime: &domain.ZonedTime{Time: point}})
	if err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if rows := countNotes(ctx, t, docker, restored.Host, passwords.Admin); rows != 150 {
		t.Fatalf("restored to %s: %d rows, want 150", point, rows)
	}
	if body := routineBody(ctx, t, docker, restored.Host, passwords.Admin); body != routineText {
		t.Errorf("restored routine body %q, want %q", body, routineText)
	}

	target, err := adapter.InPlaceRecoveryTarget(ctx, inst, domain.RestoreRequest{BackupID: first.ID})
	if err != nil {
		t.Fatalf("in-place target: %v", err)
	}
	if err := adapter.ReplaceDatabase(ctx, inst, target); err != nil {
		t.Fatalf("ReplaceDatabase: %v", err)
	}
	if rows := countNotes(ctx, t, docker, inst.Namespace, passwords.Admin); rows != 100 {
		t.Fatalf("in place: %d rows, want 100", rows)
	}
	if body := routineBody(ctx, t, docker, inst.Namespace, passwords.Admin); body != routineText {
		t.Errorf("in place: routine body %q, want %q", body, routineText)
	}
	if due, err := adapter.BackupDue(ctx, inst); err != nil || !due {
		t.Fatalf("a rebuilt server is due a backup: %v %v", due, err)
	}
}

// EXC-587 on a real engine: between backups the binlogs are shipped, so a
// restore reaches a second after the last backup and the last ship itself.
//
// Run: go test -tags=integration ./internal/service/ -run TestHostMySQLShipped -v
func TestHostMySQLShippedBinlogsReachPastTheLastBackup(t *testing.T) {
	docker, err := provisioner.NewRealDockerClient(provisioner.DockerClientOptions{})
	if err != nil {
		t.Skipf("no docker daemon available: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	suffix := time.Now().UnixNano() % 1_000_000
	source, atPoint, atLatest := fmt.Sprintf("it-mss-%d", suffix), fmt.Sprintf("it-msp-%d", suffix), fmt.Sprintf("it-msl-%d", suffix)
	mysqlProv := provisioner.NewDockerMySQLProvisioner(docker)
	plan := config.TierConfig{Memory: "1Gi", CPU: "1", Instances: 1}
	result, err := mysqlProv.Provision(ctx, domain.ProvisioningRequest{ProjectName: source, DBType: domain.MySQL, DatabaseName: "shop"}, plan, func(domain.ProvisioningStage) {})
	for _, project := range []string{source, atPoint, atLatest} {
		t.Cleanup(func() { _ = mysqlProv.RemoveData(context.Background(), project) })
	}
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	passwords := provisioner.MySQLPasswords{Admin: "Adm1n-" + source, App: "app-" + source, AuthAdmin: "auth-" + source, Watcher: "cdc-" + source}
	if err := mysqlProv.EnsurePlatformUsers(ctx, result.Namespace, source, "shop", passwords); err != nil {
		t.Fatalf("EnsurePlatformUsers: %v", err)
	}
	inst := &domain.DatabaseInstance{ProjectID: source, OrgID: "org1", DBType: domain.MySQL, DeploymentMode: domain.ModeDocker,
		Tier: domain.Free, Namespace: result.Namespace, Host: result.Host, DatabaseName: "shop", MySQLVersion: config.DefaultMySQLVersion()}
	instances := emptyInstanceStore(t)
	if err := instances.Create(inst); err != nil {
		t.Fatal(err)
	}
	adapter := NewHostMySQLBackupAdapter(HostMySQLBackupAdapterConfig{
		Docker: docker, MySQL: mysqlProv, Streamer: NewDockerStreamer(docker.RawClient()), Uploader: newFakeS3Uploader(),
		Records: &fakeBackupRecordStore{}, Bucket: "it", KeyPrefix: "backups/", Instances: instances,
	})
	adapter.SetProjectRegistrar(&fakeRegistrar{store: instances})
	adapter.SetDatabaseProbe(alwaysAnswers{})
	adapter.SetRestorePlanSource(&fakeRestorePlans{plan: RestorePlan{Tier: domain.Free, Config: plan}})

	db := hostMySQL(ctx, t, docker, result.Namespace, passwords.Admin)
	execAll(ctx, t, db, "CREATE TABLE notes (id INT AUTO_INCREMENT PRIMARY KEY, body TEXT)", insertNotes(100))
	if _, err := adapter.TriggerManual(ctx, inst); err != nil {
		t.Fatalf("backup: %v", err)
	}
	execAll(ctx, t, db, insertNotes(50))
	// A time is restored only once it is well after the backup.
	time.Sleep(storeClockSlack + 2*time.Second)
	point := time.Now().UTC().Truncate(time.Second)
	time.Sleep(1100 * time.Millisecond)
	execAll(ctx, t, db, insertNotes(25))
	time.Sleep(1100 * time.Millisecond)
	if err := adapter.ShipBinlogs(ctx, inst); err != nil {
		t.Fatalf("ship: %v", err)
	}
	execAll(ctx, t, db, insertNotes(10))
	_ = db.Close()

	window, err := adapter.RestoreWindow(ctx, inst)
	if err != nil || window == nil || window.Latest.Before(point) {
		t.Fatalf("window %+v %v does not reach past the backup", window, err)
	}
	for _, restore := range []struct {
		project string
		at      time.Time
		rows    int
	}{{atPoint, point, 150}, {atLatest, window.Latest, 175}} {
		restored, err := adapter.Restore(ctx, inst, domain.RestoreRequest{NewProjectName: restore.project, TargetProjectID: restore.project,
			TargetTime: &domain.ZonedTime{Time: restore.at}})
		if err != nil {
			t.Fatalf("Restore at %s: %v", restore.at, err)
		}
		if rows := countNotes(ctx, t, docker, restored.Host, passwords.Admin); rows != restore.rows {
			t.Fatalf("restored to %s: %d rows, want %d", restore.at, rows, restore.rows)
		}
	}
	late := &domain.ZonedTime{Time: window.Latest.Add(time.Second)}
	if err := adapter.CheckRestoreTarget(ctx, inst, domain.RestoreRequest{TargetTime: late}); err == nil {
		t.Fatal("a point after the last ship was accepted")
	}
}

// A time shortly after a backup is restored from the one before it, rows as they were then, to a new project and in
// place.
//
// Run: go test -tags=integration ./internal/service/ -run TestHostMySQLTimeNearABackup -v
func TestHostMySQLTimeNearABackupIsRestoredFromTheOneBefore(t *testing.T) {
	docker, err := provisioner.NewRealDockerClient(provisioner.DockerClientOptions{})
	if err != nil {
		t.Fatalf("no docker daemon available: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	suffix := time.Now().UnixNano() % 1_000_000
	source, restoredID := fmt.Sprintf("it-mns-%d", suffix), fmt.Sprintf("it-mnc-%d", suffix)
	mysqlProv := provisioner.NewDockerMySQLProvisioner(docker)
	plan := config.TierConfig{Memory: "1Gi", CPU: "1", Instances: 1}
	for _, project := range []string{source, restoredID} {
		t.Cleanup(func() { _ = mysqlProv.RemoveData(context.Background(), project) })
	}
	result, err := mysqlProv.Provision(ctx, domain.ProvisioningRequest{ProjectName: source, DBType: domain.MySQL, DatabaseName: "shop"}, plan, func(domain.ProvisioningStage) {})
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	passwords := provisioner.MySQLPasswords{Admin: "Adm1n-" + source, App: "app-" + source, AuthAdmin: "auth-" + source, Watcher: "cdc-" + source}
	if err := mysqlProv.EnsurePlatformUsers(ctx, result.Namespace, source, "shop", passwords); err != nil {
		t.Fatalf("EnsurePlatformUsers: %v", err)
	}
	inst := &domain.DatabaseInstance{ProjectID: source, OrgID: "org1", DBType: domain.MySQL, DeploymentMode: domain.ModeDocker,
		Tier: domain.Free, Namespace: result.Namespace, Host: result.Host, DatabaseName: "shop", MySQLVersion: config.DefaultMySQLVersion()}
	instances := emptyInstanceStore(t)
	if err := instances.Create(inst); err != nil {
		t.Fatal(err)
	}
	adapter := NewHostMySQLBackupAdapter(HostMySQLBackupAdapterConfig{
		Docker: docker, MySQL: mysqlProv, Streamer: NewDockerStreamer(docker.RawClient()), Uploader: newFakeS3Uploader(),
		Records: &fakeBackupRecordStore{}, Bucket: "it", KeyPrefix: "backups/", Instances: instances,
	})
	adapter.SetProjectRegistrar(&fakeRegistrar{store: instances})
	adapter.SetDatabaseProbe(alwaysAnswers{})
	adapter.SetRestorePlanSource(&fakeRestorePlans{plan: RestorePlan{Tier: domain.Free, Config: plan}})

	db := hostMySQL(ctx, t, docker, result.Namespace, passwords.Admin)
	execAll(ctx, t, db, "CREATE TABLE notes (id INT AUTO_INCREMENT PRIMARY KEY, body TEXT)", insertNotes(5))
	first, err := adapter.TriggerManual(ctx, inst)
	if err != nil {
		t.Fatalf("first backup: %v", err)
	}
	// A time is restored only once it is well after the backup.
	time.Sleep(storeClockSlack + 2*time.Second)
	execAll(ctx, t, db, insertNotes(3), "UPDATE notes SET body = 'changed' WHERE id = 2")
	if _, err := adapter.RunScheduled(ctx, inst); err != nil {
		t.Fatalf("second backup: %v", err)
	}
	execAll(ctx, t, db, "DELETE FROM notes WHERE id = 4", insertNotes(1))
	time.Sleep(1100 * time.Millisecond)
	point, want := time.Now().UTC().Truncate(time.Second), noteRows(ctx, t, db)
	time.Sleep(1100 * time.Millisecond)
	execAll(ctx, t, db, "UPDATE notes SET body = 'later' WHERE id = 1", insertNotes(2))
	if err := adapter.ShipBinlogs(ctx, inst); err != nil {
		t.Fatalf("ship: %v", err)
	}
	_ = db.Close()

	req := domain.RestoreRequest{NewProjectName: restoredID, TargetProjectID: restoredID, TargetTime: &domain.ZonedTime{Time: point}}
	target, err := adapter.InPlaceRecoveryTarget(ctx, inst, req)
	if err != nil {
		t.Fatalf("in-place target: %v", err)
	}
	if before, err := adapter.InPlaceRecoveryTarget(ctx, inst, domain.RestoreRequest{BackupID: first.ID}); err != nil || target[hostTargetBase] != before[hostTargetBase] {
		t.Fatalf("restored from %v, want the first backup, %v %v", target[hostTargetBase], before[hostTargetBase], err)
	}
	restored, err := adapter.Restore(ctx, inst, req)
	if err != nil {
		t.Fatalf("Restore: %v", err)
	}
	copied := hostMySQL(ctx, t, docker, restored.Host, passwords.Admin)
	defer copied.Close()
	if got := noteRows(ctx, t, copied); got != want {
		t.Errorf("a new project at %s: %s, want %s", point, got, want)
	}
	if err := adapter.ReplaceDatabase(ctx, inst, target); err != nil {
		t.Fatalf("ReplaceDatabase: %v", err)
	}
	replaced := hostMySQL(ctx, t, docker, inst.Namespace, passwords.Admin)
	defer replaced.Close()
	if got := noteRows(ctx, t, replaced); got != want {
		t.Errorf("in place at %s: %s, want %s", point, got, want)
	}
}

// noteRows is every row of notes, in order.
func noteRows(ctx context.Context, t *testing.T, db *sql.DB) string {
	t.Helper()
	var rows string
	if err := db.QueryRowContext(ctx, "SELECT GROUP_CONCAT(id, ':', body ORDER BY id SEPARATOR ' ') FROM notes").Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

// routineText is the text of a stored routine; a restore gives it back byte for byte.
const routineText = "BEGIN\r\n  SELECT COUNT(*) FROM notes;\r\nEND"

func routineBody(ctx context.Context, t *testing.T, docker *provisioner.RealDockerClient, container, password string) string {
	t.Helper()
	db := hostMySQL(ctx, t, docker, container, password)
	defer db.Close()
	var body string
	if err := db.QueryRowContext(ctx, "SELECT ROUTINE_DEFINITION FROM information_schema.ROUTINES WHERE ROUTINE_SCHEMA = 'shop' AND ROUTINE_NAME = 'count_notes'").Scan(&body); err != nil {
		t.Fatalf("read the routine in %s: %v", container, err)
	}
	return body
}

func insertNotes(count int) string {
	return fmt.Sprintf("INSERT INTO notes (body) SELECT 'note' FROM (WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < %d) SELECT i FROM n) rows_", count)
}

func execAll(ctx context.Context, t *testing.T, db *sql.DB, statements ...string) {
	t.Helper()
	for _, statement := range statements {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

func countNotes(ctx context.Context, t *testing.T, docker *provisioner.RealDockerClient, container, password string) int {
	t.Helper()
	db := hostMySQL(ctx, t, docker, container, password)
	defer db.Close()
	var rows int
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM notes").Scan(&rows); err != nil {
		t.Fatalf("count in %s: %v", container, err)
	}
	return rows
}

// hostMySQL opens the container's published port as admin over TLS,
// verifying the server against the container's own CA under the name the
// platform records for it (EXC-589).
func hostMySQL(ctx context.Context, t *testing.T, docker *provisioner.RealDockerClient, container, password string) *sql.DB {
	t.Helper()
	return hostMySQLAs(ctx, t, docker, container, provisioner.MySQLUserAdmin, password, "shop")
}

// hostMySQLAs is hostMySQL as another platform user, in another database.
func hostMySQLAs(ctx context.Context, t *testing.T, docker *provisioner.RealDockerClient, container, user, password, database string) *sql.DB {
	t.Helper()
	state, err := docker.ContainerState(ctx, container)
	if err != nil || state.HostPorts["3306"] == 0 {
		t.Fatalf("published port of %s: %+v %v", container, state, err)
	}
	ca, err := provisioner.MySQLServerCA(ctx, docker, container)
	if err != nil {
		t.Fatalf("server CA of %s: %v", container, err)
	}
	tlsConfig, err := mysqltls.ClientConfig(ca, container)
	if err != nil {
		t.Fatal(err)
	}
	cfg := mysql.NewConfig()
	cfg.User, cfg.Passwd, cfg.DBName = user, password, database
	cfg.Net, cfg.Addr, cfg.TLS = "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(state.HostPorts["3306"])), tlsConfig
	connector, err := mysql.NewConnector(cfg)
	if err != nil {
		t.Fatalf("connector: %v", err)
	}
	return sql.OpenDB(connector)
}
