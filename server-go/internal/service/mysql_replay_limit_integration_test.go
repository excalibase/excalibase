//go:build integration

package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// EXC-1289 on a real engine with 1 GiB: a restore replaying a change just under
// the limit succeeds; one just over it is refused and the database stays.
//
// Run: go test -tags=integration ./internal/service/ -run TestHostMySQLReplayLimit -v
func TestHostMySQLReplayLimitOnARealServer(t *testing.T) {
	docker, err := provisioner.NewRealDockerClient(provisioner.DockerClientOptions{})
	if err != nil {
		t.Skipf("no docker daemon available: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	project := fmt.Sprintf("it-myl-%d", time.Now().UnixNano()%1_000_000)
	mysqlProv := provisioner.NewDockerMySQLProvisioner(docker)
	plan := config.TierConfig{Memory: "1Gi", CPU: "1", Instances: 1}
	result, err := mysqlProv.Provision(ctx, domain.ProvisioningRequest{ProjectName: project, DBType: domain.MySQL, DatabaseName: "shop"}, plan, func(domain.ProvisioningStage) {})
	t.Cleanup(func() { _ = mysqlProv.RemoveData(context.Background(), project) })
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	passwords := provisioner.MySQLPasswords{Admin: "Adm1n-" + project, App: "app-" + project, AuthAdmin: "auth-" + project, Watcher: "cdc-" + project}
	if err := mysqlProv.EnsurePlatformUsers(ctx, result.Namespace, project, "shop", passwords); err != nil {
		t.Fatalf("EnsurePlatformUsers: %v", err)
	}
	inst := &domain.DatabaseInstance{ProjectID: project, OrgID: "org1", DBType: domain.MySQL, DeploymentMode: domain.ModeDocker,
		Tier: domain.Free, Namespace: result.Namespace, Host: result.Host, DatabaseName: "shop", MySQLVersion: config.DefaultMySQLVersion()}
	instances := emptyInstanceStore(t)
	if err := instances.Create(inst); err != nil {
		t.Fatal(err)
	}
	adapter := NewHostMySQLBackupAdapter(HostMySQLBackupAdapterConfig{
		Docker: docker, MySQL: mysqlProv, Streamer: NewDockerStreamer(docker.RawClient()), Uploader: newFakeS3Uploader(),
		Records: &fakeBackupRecordStore{}, Bucket: "it", KeyPrefix: "backups/", Instances: instances,
	})
	adapter.SetRestorePlanSource(&fakeRestorePlans{plan: RestorePlan{Tier: domain.Free, Config: plan}})

	db := hostMySQL(ctx, t, docker, result.Namespace, passwords.Admin)
	execAll(ctx, t, db, "CREATE TABLE big (id INT AUTO_INCREMENT PRIMARY KEY, v INT NOT NULL DEFAULT 0, body VARCHAR(1000))",
		"INSERT INTO big (body) VALUES (REPEAT('a', 1000))")
	for range 14 { // 16384 rows
		execAll(ctx, t, db, "INSERT INTO big (body) SELECT body FROM big")
	}
	if _, err := adapter.TriggerManual(ctx, inst); err != nil {
		t.Fatalf("first backup: %v", err)
	}
	// A time is offered only once it is surely after the backup.
	time.Sleep(storeClockSlack + time.Second)
	// An update writes each row twice, about 2 KiB of binlog: 4000 rows are
	// under the 24 MiB a 1 GiB server is given, 13000 just over it.
	update := func(rows int, letter string) time.Time {
		execAll(ctx, t, db, fmt.Sprintf("UPDATE big SET v = v + 1, body = REPEAT('%s', 1000) ORDER BY id LIMIT %d", letter, rows))
		time.Sleep(1100 * time.Millisecond)
		moment := time.Now().UTC().Truncate(time.Second)
		time.Sleep(1100 * time.Millisecond)
		return moment
	}
	under := update(4000, "b")
	over := update(13000, "c")
	_ = db.Close()
	if _, err := adapter.RunScheduled(ctx, inst); err != nil {
		t.Fatalf("second backup: %v", err)
	}

	_, err = adapter.InPlaceRecoveryTarget(ctx, inst, domain.RestoreRequest{TargetTime: &domain.ZonedTime{Time: over}})
	if !errors.Is(err, ErrRestoreTargetInvalid) || !strings.Contains(err.Error(), "just before that change") {
		t.Fatalf("a change over the limit: %v", err)
	}
	t.Log(err)
	target, err := adapter.InPlaceRecoveryTarget(ctx, inst, domain.RestoreRequest{TargetTime: &domain.ZonedTime{Time: under}})
	if err != nil {
		t.Fatalf("a change under the limit: %v", err)
	}
	if err := adapter.ReplaceDatabase(ctx, inst, target); err != nil {
		t.Fatalf("ReplaceDatabase: %v", err)
	}
	if sum := sumOfBig(ctx, t, hostMySQL(ctx, t, docker, result.Namespace, passwords.Admin)); sum != 4000 {
		t.Fatalf("restored rows changed %d times, want 4000", sum)
	}
}

func sumOfBig(ctx context.Context, t *testing.T, db *sql.DB) int {
	t.Helper()
	defer db.Close()
	var sum int
	if err := db.QueryRowContext(ctx, "SELECT SUM(v) FROM big").Scan(&sum); err != nil {
		t.Fatal(err)
	}
	return sum
}
