//go:build integration

package service

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/testutil"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerstart"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

// guardedMySQL runs the guard's commands in a real server's container. endOne ends the first
// session a list names before the caller sees the list, as a client leaving by itself would.
type guardedMySQL struct {
	id     string
	endOne bool
	ended  string
}

func (c *guardedMySQL) StreamExecInPod(ctx context.Context, _, _, _ string, cmd []string, stdin io.Reader, stdout io.Writer) error {
	input, err := io.ReadAll(stdin)
	if err != nil {
		return err
	}
	var out, failed bytes.Buffer
	command := exec.CommandContext(ctx, "docker", append([]string{"exec", "-i", c.id}, cmd...)...)
	command.Stdin, command.Stdout, command.Stderr = bytes.NewReader(input), &out, &failed
	if err := command.Run(); err != nil {
		return fmt.Errorf("%w: %s", err, failed.String())
	}
	if ids := strings.Fields(out.String()); c.endOne && strings.Contains(string(input), "processlist") {
		c.endOne, c.ended = false, ids[0]
		if _, err := c.root(ctx, "KILL "+ids[0]+";"); err != nil {
			return err
		}
	}
	_, err = stdout.Write(out.Bytes())
	return err
}

func (c *guardedMySQL) root(ctx context.Context, statements string) (string, error) {
	command := exec.CommandContext(ctx, "docker", "exec", "-i", c.id, "mysql",
		"--defaults-extra-file="+provisioner.MOCOAdminDefaultsFile, "--batch", "--skip-column-names")
	command.Stdin = strings.NewReader(statements)
	out, err := command.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%w: %s", err, out)
	}
	return string(out), nil
}

func startGuardedMySQL(ctx context.Context, t *testing.T) *guardedMySQL {
	t.Helper()
	password := testutil.FixturePassword("mysql-guard-root")
	if err := imagepull.EnsureLocal(ctx, testimages.MySQL84); err != nil {
		t.Fatal(err)
	}
	server, err := containerstart.Start(ctx, func() (testcontainers.Container, error) {
		return testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
			ContainerRequest: testcontainers.ContainerRequest{Image: testimages.MySQL84, Env: map[string]string{"MYSQL_ROOT_PASSWORD": password},
				Entrypoint: []string{"sh", "-c", "mkdir -p /mysql-credentials && printf '[client]\\nuser=root\\npassword=" + password +
					"\\n' > " + provisioner.MOCOAdminDefaultsFile + " && exec docker-entrypoint.sh mysqld"},
				// The first start runs a temporary server on port 0; only the real one logs 3306.
				WaitingFor: wait.ForLog("ready for connections.*port: 3306 ").AsRegexp().WithStartupTimeout(8 * time.Minute)},
			Started: true,
		})
	}, containerstart.Terminate)
	testcontainers.CleanupContainer(t, server)
	if err != nil {
		t.Fatalf("start MySQL: %v", err)
	}
	return &guardedMySQL{id: server.GetContainerID()}
}

// openSession leaves the login connected for as long as the test runs.
func (c *guardedMySQL) openSession(ctx context.Context, t *testing.T, name, password string) {
	t.Helper()
	session := exec.CommandContext(ctx, "docker", "exec", "-e", "MYSQL_PWD="+password, c.id, "mysql", "-u"+name, "-e", "SELECT SLEEP(300)")
	if err := session.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Process.Kill(); _ = session.Wait() })
}

func awaitSessions(t *testing.T, want int, list func() []string) []string {
	t.Helper()
	for until := time.Now().Add(time.Minute); time.Now().Before(until); time.Sleep(time.Second) {
		if open := list(); len(open) == want {
			return open
		}
	}
	t.Fatalf("the %d sessions did not appear", want)
	return nil
}

// EXC-1260 on a real server: the hold ends every session the customer had, also when one of them
// leaves between the list and its KILL, and the logins keep only what frees room.
func TestMySQLGuardEndsEverySessionOnARealServer(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Minute)
	defer cancel()
	mysql := startGuardedMySQL(ctx, t)
	password := testutil.FixturePassword("mysql-guard-customer")
	root := func(statements string) string {
		t.Helper()
		out, err := mysql.root(ctx, statements)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(out)
	}
	root("CREATE DATABASE app_db; CREATE TABLE app_db.notes (x INT);")
	logins := mysqlCustomerLogins()
	for _, name := range logins {
		account := provisioner.MySQLAccount(name)
		root("CREATE USER " + account + " IDENTIFIED BY '" + password + "'; GRANT ALL PRIVILEGES ON `app\\_db`.* TO " + account + ";")
		mysql.openSession(ctx, t, name, password)
	}
	list := "SELECT ID FROM information_schema.processlist WHERE USER IN ('" + strings.Join(logins, "', '") + "');"
	open := awaitSessions(t, len(logins), func() []string { return strings.Fields(root(list)) })

	lab := newMySQLGuardLab(t)
	lab.guard.adapter.SetPodStreamer(mysql)
	mysql.endOne = true
	cluster := lab.mock.CRDs[sourceClusterKey]
	if err := lab.guard.takeRights(ctx, lab.inst, k8s.WithMySQLDiskReadOnly(cluster, k8s.DiskReadOnly{})); err != nil {
		t.Fatalf("take the rights: %v", err)
	}
	if !slices.Contains(open, mysql.ended) {
		t.Fatalf("no session left by itself: %q of %v", mysql.ended, open)
	}
	if left := root(list); left != "" || !lab.writersEnded() {
		t.Fatalf("sessions left %q, writers ended %v", left, lab.writersEnded())
	}
	// A reset grants everything again and a client connects before the next look.
	again := provisioner.MySQLAccount(logins[0])
	root("GRANT ALL PRIVILEGES ON `app\\_db`.* TO " + again + ";")
	mysql.openSession(ctx, t, logins[0], password)
	awaitSessions(t, 1, func() []string { return strings.Fields(root(list)) })
	if err := lab.guard.takeRights(ctx, lab.inst, lab.mock.CRDs[sourceClusterKey]); err != nil {
		t.Fatalf("take the rights again: %v", err)
	}
	if left := root(list); left != "" || !lab.writersEnded() {
		t.Fatalf("after the grant: sessions left %q, writers ended %v", left, lab.writersEnded())
	}
	for _, name := range logins {
		if grants := root("SHOW GRANTS FOR " + provisioner.MySQLAccount(name) + ";"); strings.Contains(grants, "INSERT") || !strings.Contains(grants, "DELETE") {
			t.Errorf("%s: %s", name, grants)
		}
	}
}
