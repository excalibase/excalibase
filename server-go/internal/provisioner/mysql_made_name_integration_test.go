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

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerexec"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerstart"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

// EXC-1341: a server with partial_revokes on, as on Kubernetes, reads the name in a grant letter by letter.
// The names made for "my shop" and for a second "app" open for the logins there, one with an underscore does not.
func TestMySQLLogins_OpenAMadeNameWithPartialRevokesOn(t *testing.T) {
	ctx := context.Background()
	if err := imagepull.EnsureLocal(ctx, testimages.MySQL84); err != nil {
		t.Fatal(err)
	}
	server, err := containerstart.Start(ctx, func() (testcontainers.Container, error) {
		return testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
			ContainerRequest: testcontainers.ContainerRequest{
				Image: testimages.MySQL84, Env: map[string]string{"MYSQL_ROOT_PASSWORD": "root-pw"}, ExposedPorts: []string{"3306/tcp"},
				Cmd:        []string{"--partial-revokes=ON"},
				WaitingFor: wait.ForLog("port: 3306  MySQL Community Server").WithStartupTimeout(3 * time.Minute),
			},
			Started: true,
		})
	}, containerstart.Terminate)
	if err != nil {
		t.Fatalf("start mysql: %v", err)
	}
	t.Cleanup(func() { _ = server.Terminate(context.Background()) })
	passwords := MySQLPasswords{Admin: "pw-admin", App: "pw-app", AuthAdmin: "pw-auth", Watcher: "pw-watcher", Reader: "pw-reader", Runtime: "pw-runtime"}
	run := func(user, password, script string) string {
		return containerexec.Must(ctx, t, server, []string{"sh", "-c",
			`printf '%s' "$1" | mysql --protocol=tcp -h127.0.0.1 -u"$2" --batch --skip-column-names 2>&1 || true`, "sh", script, user},
			tcexec.WithEnv([]string{"MYSQL_PWD=" + password}))
	}
	taken := map[string]bool{"app": true}
	cases := map[string]bool{
		domain.DatabaseNameBesideOthers(domain.MySQL, "my shop", taken): true,
		domain.DatabaseNameBesideOthers(domain.MySQL, "app", taken):     true,
		"my_shop": false,
	}
	for name, opens := range cases {
		run("root", "root-pw", "CREATE DATABASE `"+name+"`;\n"+MySQLPlatformUsersSQL(name, passwords))
		for user, password := range map[string]string{MySQLUserAdmin: passwords.Admin, MySQLUserApp: passwords.App, MySQLUserRuntime: passwords.Runtime} {
			out := run(user, password, "USE `"+name+"`; CREATE TABLE t_"+user+" (id INT); INSERT INTO t_"+user+" VALUES (7); SELECT id FROM t_"+user+";")
			if opened := strings.TrimSpace(out) == "7"; opened != opens {
				t.Errorf("%s as %s: opened %v, want %v: %s", name, user, opened, opens, out)
			}
		}
	}
}
