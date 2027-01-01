//go:build integration

package service

import (
	"context"
	"database/sql"
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// EXC-1370 on a single host: the database has an event that inserts into an auto-increment table every second.
// A restore to a time after the last backup replays without the event running: every row of the source up to
// the point is there once, and the event runs again afterwards.
//
// Run: go test -tags=integration ./internal/service/ -run TestHostMySQLRestoreBesideAnEvent -v
func TestHostMySQLRestoreBesideAnEvent(t *testing.T) {
	docker, err := provisioner.NewRealDockerClient(provisioner.DockerClientOptions{})
	if err != nil {
		t.Fatalf("this test needs docker, and must not pass without it: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	suffix := time.Now().UnixNano() % 1_000_000
	source, restoredID := fmt.Sprintf("it-mye-%d", suffix), fmt.Sprintf("it-myf-%d", suffix)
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
	execAll(ctx, t, db, "CREATE TABLE ticks (id INT AUTO_INCREMENT PRIMARY KEY, server CHAR(36) NOT NULL)",
		"CREATE EVENT tick ON SCHEDULE EVERY 1 SECOND DO INSERT INTO ticks (server) VALUES (@@server_uuid)",
		"CREATE TABLE bulk (id INT AUTO_INCREMENT PRIMARY KEY, body VARCHAR(1000))",
		// One the customer switched off.
		"CREATE EVENT paused ON SCHEDULE EVERY 1 SECOND DISABLE DO SELECT 1",
		// EXC-1394: one-time events of the backup, past their time when restored: one dropped, one moved, and one
		// left alone that is due only after the point.
		"CREATE TABLE ran (event VARCHAR(20))",
		"CREATE EVENT gone ON SCHEDULE AT NOW() + INTERVAL 1 HOUR DO INSERT INTO ran VALUES ('gone')",
		"CREATE EVENT moved ON SCHEDULE AT NOW() + INTERVAL 1 HOUR DO INSERT INTO ran VALUES ('moved')",
		"ALTER EVENT gone ON SCHEDULE AT NOW() + INTERVAL 25 SECOND",
		"ALTER EVENT moved ON SCHEDULE AT NOW() + INTERVAL 25 SECOND",
		// Switched off and past its time before the backup: the server keeps it, a load on a later clock does not.
		"CREATE EVENT expired ON SCHEDULE AT NOW() + INTERVAL 2 SECOND DISABLE DO SELECT 1",
		"DO SLEEP(5)",
		"CREATE EVENT later ON SCHEDULE AT NOW() + INTERVAL 45 SECOND DO INSERT INTO ran VALUES ('later')",
		// Kept once its time is past: made on an earlier clock it would run in the copy.
		"CREATE EVENT kept ON SCHEDULE AT NOW() + INTERVAL 45 SECOND ON COMPLETION PRESERVE DO INSERT INTO ran VALUES ('kept')")
	// The clock of the load is also the age of an account's password.
	asHostRoot(ctx, t, result.Namespace, "CREATE USER aged@'%' IDENTIFIED BY 'Aged-"+source+"' PASSWORD EXPIRE INTERVAL 1 DAY")
	if _, err := adapter.TriggerManual(ctx, inst); err != nil {
		t.Fatalf("backup: %v", err)
	}
	execAll(ctx, t, db, "DROP EVENT gone", "DROP EVENT expired", "ALTER EVENT moved ON SCHEDULE AT '2037-01-01 00:00:00'")
	// Enough after the backup that the replay lasts several of the event's turns.
	for range 40 {
		execAll(ctx, t, db, "INSERT INTO bulk (body) SELECT REPEAT('x', 900) FROM (WITH RECURSIVE n(i) AS "+
			"(SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < 1000) SELECT i FROM n) r",
			"UPDATE bulk SET body = REVERSE(body) ORDER BY id DESC LIMIT 5000")
	}
	// A time is restored only once it is well after the backup.
	time.Sleep(storeClockSlack + 2*time.Second)
	point := time.Now().UTC().Truncate(time.Second)
	// "later" is still ahead at the point and past at the restore.
	time.Sleep(3 * time.Second)
	var sourceServer string
	if err := db.QueryRowContext(ctx, "SELECT @@server_uuid").Scan(&sourceServer); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	time.Sleep(45 * time.Second)
	if _, err := adapter.RunScheduled(ctx, inst); err != nil {
		t.Fatalf("ship: %v", err)
	}

	restored, err := adapter.Restore(ctx, inst, domain.RestoreRequest{NewProjectName: restoredID, TargetProjectID: restoredID, TargetTime: &domain.ZonedTime{Time: point}})
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	copyDB := hostMySQL(ctx, t, docker, restored.Namespace, passwords.Admin)
	defer copyDB.Close()
	var events string
	var ticks, last int
	if err := copyDB.QueryRowContext(ctx, "SELECT @@GLOBAL.event_scheduler").Scan(&events); err != nil || !strings.EqualFold(events, "ON") {
		t.Errorf("events after the restore: %q (%v)", events, err)
	}
	if err := copyDB.QueryRowContext(ctx, "SELECT COUNT(*), MAX(id) FROM ticks WHERE server = ?", sourceServer).Scan(&ticks, &last); err != nil {
		t.Fatal(err)
	}
	requireEvents(ctx, t, copyDB, "kept:DISABLED,moved:ENABLED,paused:DISABLED,tick:ENABLED")
	time.Sleep(3 * time.Second)
	var ran int
	if err := copyDB.QueryRowContext(ctx, "SELECT COUNT(*) FROM ran").Scan(&ran); err != nil || ran != 0 {
		t.Errorf("%d events ran in the copy (%v): none was due before the point", ran, err)
	}
	young := asHostRoot(ctx, t, restored.Namespace, "SELECT password_last_changed > NOW() - INTERVAL 1 HOUR FROM mysql.user WHERE user = 'aged'")
	if young != "1" {
		t.Errorf("an account's password is old in the copy (%q), so it is expired at its first login", young)
	}
	if ticks < 3 || ticks != last {
		t.Errorf("the source's rows: %d, the last is %d: rows are missing or were taken by the restored server's event", ticks, last)
	}
}

func requireEvents(ctx context.Context, t *testing.T, copyDB *sql.DB, want string) {
	t.Helper()
	var names string
	query := "SELECT GROUP_CONCAT(EVENT_NAME, ':', STATUS ORDER BY EVENT_NAME) FROM information_schema.EVENTS WHERE EVENT_SCHEMA = 'shop'"
	if err := copyDB.QueryRowContext(ctx, query).Scan(&names); err != nil || names != want {
		t.Errorf("events of the copy %q (%v), the source has %s", names, err, want)
	}
}

func asHostRoot(ctx context.Context, t *testing.T, container, statement string) string {
	t.Helper()
	out, err := exec.CommandContext(ctx, "docker", "exec", container, "mysql", "--socket="+provisioner.MySQLSocket,
		"-uroot", "--batch", "--skip-column-names", "-e", statement).CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v: %s", statement, err, out)
	}
	return strings.TrimSpace(string(out))
}
