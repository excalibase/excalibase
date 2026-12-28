//go:build integration

package service

import (
	"context"
	"database/sql"
	"fmt"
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
		"CREATE EVENT paused ON SCHEDULE EVERY 1 SECOND DISABLE DO SELECT 1")
	if _, err := adapter.TriggerManual(ctx, inst); err != nil {
		t.Fatalf("backup: %v", err)
	}
	// Enough after the backup that the replay lasts several of the event's turns.
	for range 40 {
		execAll(ctx, t, db, "INSERT INTO bulk (body) SELECT REPEAT('x', 900) FROM (WITH RECURSIVE n(i) AS "+
			"(SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < 1000) SELECT i FROM n) r",
			"UPDATE bulk SET body = REVERSE(body) ORDER BY id DESC LIMIT 5000")
	}
	time.Sleep(3 * time.Second)
	point := time.Now().UTC().Truncate(time.Second)
	time.Sleep(3 * time.Second)
	var sourceServer string
	if err := db.QueryRowContext(ctx, "SELECT @@server_uuid").Scan(&sourceServer); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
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
	requireEvents(ctx, t, copyDB, "paused:DISABLED,tick:ENABLED")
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
