//go:build integration

package provisioner

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	tcexec "github.com/testcontainers/testcontainers-go/exec"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/excalibase/provisioning-poc/internal/dbscript"
	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerexec"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerstart"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

// The cluster operator's own client file turns autocommit off, so a batch that changes rows and does not commit
// loses them when the client ends. Each batch is read back here by another client.
func TestMySQLBatches_AreSavedByAClientWithoutAutocommit(t *testing.T) {
	ctx := context.Background()
	if err := imagepull.EnsureLocal(ctx, testimages.MySQL84); err != nil {
		t.Fatal(err)
	}
	server, err := containerstart.Start(ctx, func() (testcontainers.Container, error) {
		return testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
			ContainerRequest: testcontainers.ContainerRequest{
				Image: testimages.MySQL84, Env: map[string]string{"MYSQL_ROOT_PASSWORD": "root-pw"}, ExposedPorts: []string{"3306/tcp"},
				WaitingFor: wait.ForLog("port: 3306  MySQL Community Server").WithStartupTimeout(3 * time.Minute),
			},
			Started: true,
		})
	}, containerstart.Terminate)
	if err != nil {
		t.Fatalf("start mysql: %v", err)
	}
	t.Cleanup(func() { _ = server.Terminate(context.Background()) })
	client := func(ctx context.Context, script string) (string, error) {
		return containerexec.Must(ctx, t, server, []string{"sh", "-c",
			`printf '%s' "$1" | mysql -uroot --init-command='SET autocommit=0' --batch --skip-column-names`, "sh", script},
			tcexec.WithEnv([]string{"MYSQL_PWD=root-pw"})), nil
	}
	read := func(query string) string {
		out, err := client(ctx, query+";\n")
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(out)
	}
	seed := "CREATE DATABASE IF NOT EXISTS auth;\nCREATE TABLE IF NOT EXISTS auth.api_keys (id INT PRIMARY KEY, revoked_at DATETIME(6) NULL);\n" +
		"CREATE TABLE IF NOT EXISTS auth.refresh_tokens (id INT);\n" +
		"DELETE FROM auth.api_keys;\nDELETE FROM auth.refresh_tokens;\n" +
		"INSERT INTO auth.api_keys (id) VALUES (1), (2);\nINSERT INTO auth.refresh_tokens VALUES (1);\nCOMMIT;\n"
	if read("SELECT @@autocommit") != "0" {
		t.Fatal("the client under test has autocommit on, unlike the cluster's")
	}
	batches := map[string]struct{ sql, liveKeys string }{
		"a copy restored into a new project": {MySQLEndUserSessionsRevokeSQL, "0"},
		"a restore in place":                 {MySQLEndUserSignInsEndSQL, "2"},
	}
	for name, batch := range batches {
		if _, err := client(ctx, seed); err != nil {
			t.Fatal(err)
		}
		if _, err := dbscript.MySQL(ctx, batch.sql, client); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if left := read("SELECT COUNT(*) FROM auth.refresh_tokens"); left != "0" {
			t.Errorf("%s: %s sign-ins are still there", name, left)
		}
		if live := read("SELECT COUNT(*) FROM auth.api_keys WHERE revoked_at IS NULL"); live != batch.liveKeys {
			t.Errorf("%s: %s API keys still work, want %s", name, live, batch.liveKeys)
		}
	}
}
