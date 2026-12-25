//go:build integration

package service

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-1293 on a real single-host mysqld: a restored database brings the logins of its backup's time. One of them
// may be missing or locked there; every login on record must still open the database with its filed password.
//
// Run: go test -tags=integration ./internal/service/ -run TestRestoredMySQLTakesEveryFiledLogin -v
func TestRestoredMySQLTakesEveryFiledLogin(t *testing.T) {
	docker, err := provisioner.NewRealDockerClient(provisioner.DockerClientOptions{})
	if err != nil {
		t.Skipf("no docker daemon available: %v", err)
	}
	defer docker.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	svc, store := setupRealMySQL(t, docker)
	inst := provisionMySQL(t, svc, store, "")
	mysql := svc.SingleHostMySQL()
	t.Cleanup(func() { _ = mysql.Deprovision(context.Background(), inst.Namespace, inst.ProjectID) })

	// What a backup from before these logins were made, or were last set, brings back.
	backup := "DROP USER '" + provisioner.MySQLUserReader + "'@'%';\n" +
		"ALTER USER '" + provisioner.MySQLUserRuntime + "'@'%' ACCOUNT LOCK;\n" +
		provisioner.MySQLAlterUserSQL(provisioner.MySQLUserApp, "the-backups-password")
	if _, err := mysql.RunAccessSQL(ctx, inst.Namespace, inst.ProjectID, backup); err != nil {
		t.Fatalf("make the backup's logins: %v", err)
	}

	if err := svc.ReapplyCredentials(ctx, inst); err != nil {
		t.Errorf("ReapplyCredentials: %v", err)
	}

	for _, role := range []string{roleAdmin, roleApp, roleAuthAdmin, roleWatcher, roleReader, roleRuntime} {
		record, err := svc.vault.Get(vaultCredentialPath(inst.ProjectID, role))
		if err != nil {
			t.Fatalf("vault %s: %v", role, err)
		}
		if !signsIn(ctx, t, docker, inst, role, record["password"]) {
			t.Errorf("%s does not sign in with its filed password", role)
		}
	}
}

func setupRealMySQL(t *testing.T, docker *provisioner.RealDockerClient) (*ProvisioningService, *storage.FileSystemStore) {
	t.Helper()
	svc, store, _ := setupProvisioningTest(t)
	svc.factory = provisioner.NewFactory(provisioner.NewDockerPostgreSQLProvisioner(docker), provisioner.NewDockerMySQLProvisioner(docker))
	svc.SetDefaultDeploymentMode(domain.ModeDocker)
	svc.SetDockerClient(docker)
	svc.SetBackgroundRunner(func(run func()) { run() })
	return svc, store
}

func signsIn(ctx context.Context, t *testing.T, docker *provisioner.RealDockerClient, inst *domain.DatabaseInstance, user, password string) bool {
	t.Helper()
	code, err := docker.ExecInContainer(ctx, inst.Namespace, []string{"mysql", "--protocol=tcp", "-h127.0.0.1",
		"--ssl-mode=REQUIRED", "-u" + user, "-p" + password, "-e", "SELECT 1"})
	if err != nil {
		t.Fatalf("sign in as %s: %v", user, err)
	}
	return code == 0
}
