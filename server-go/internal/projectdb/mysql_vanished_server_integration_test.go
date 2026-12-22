//go:build integration && linux

package projectdb

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/client"
	"github.com/go-sql-driver/mysql"
	"github.com/testcontainers/testcontainers-go"
	tcnetwork "github.com/testcontainers/testcontainers-go/network"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/mysqlkeepalive"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerstart"
	"github.com/excalibase/provisioning-poc/internal/testutil/testca"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

// mysqlVanishedBound is how long a client may take to give up on a vanished
// server: the 25 s limit plus the kernel's timer granularity.
const mysqlVanishedBound = 45 * time.Second

type cuttableMySQL struct {
	ip, network, id string
	docker          *client.Client
	ca              testca.CA
}

func startCuttableMySQL(t *testing.T) *cuttableMySQL {
	t.Helper()
	ctx := context.Background()
	ca := testca.New(t, "proj_my MySQL CA")
	server := ca.Issue(t, "localhost")
	if err := imagepull.EnsureLocal(ctx, testimages.MySQL84); err != nil {
		t.Fatal(err)
	}
	nw, err := tcnetwork.New(ctx)
	if err != nil {
		t.Fatalf("network: %v", err)
	}
	t.Cleanup(func() { _ = nw.Remove(context.Background()) })
	container, err := containerstart.Start(ctx, func() (testcontainers.Container, error) {
		return testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
			ContainerRequest: testcontainers.ContainerRequest{
				Image:    testimages.MySQL84,
				Env:      map[string]string{"MYSQL_ROOT_PASSWORD": "root-pw", "MYSQL_DATABASE": "app"},
				Networks: []string{nw.Name},
				Files: []testcontainers.ContainerFile{
					{Reader: strings.NewReader(server.CertPEM), ContainerFilePath: "/etc/mysql-tls/tls.crt", FileMode: 0o644},
					{Reader: strings.NewReader(server.KeyPEM), ContainerFilePath: "/etc/mysql-tls/tls.key", FileMode: 0o644},
				},
				Cmd:        []string{"--ssl-cert=/etc/mysql-tls/tls.crt", "--ssl-key=/etc/mysql-tls/tls.key"},
				WaitingFor: wait.ForLog("port: 3306  MySQL Community Server").WithStartupTimeout(3 * time.Minute),
			},
			Started: true,
		})
	}, containerstart.Terminate)
	if err != nil {
		t.Fatalf("start mysql: %v", err)
	}
	t.Cleanup(func() { _ = container.Terminate(context.Background()) })
	ip, err := container.ContainerIP(ctx)
	if err != nil {
		t.Fatalf("container address: %v", err)
	}
	docker, err := client.NewClientWithOpts(client.FromEnv, client.WithAPIVersionNegotiation())
	if err != nil {
		t.Fatalf("docker client: %v", err)
	}
	t.Cleanup(func() { _ = docker.Close() })
	return &cuttableMySQL{ip: ip, network: nw.Name, id: container.GetContainerID(), docker: docker, ca: ca}
}

func (c *cuttableMySQL) cut(t *testing.T) {
	t.Helper()
	if err := c.docker.NetworkDisconnect(context.Background(), c.network, c.id, true); err != nil {
		t.Fatalf("cutting the network: %v", err)
	}
}

// pool opens the platform's own MySQL config (the one every project pool uses)
// to the server's address, the record's name checked as a port-forward does.
func (c *cuttableMySQL) pool(t *testing.T) *sql.DB {
	t.Helper()
	creds := map[string]string{"engine": "mysql", "host": "localhost", "port": "3306", "username": "root",
		"password": "root-pw", "database": "app", "sslrootcert": c.ca.PEM}
	config, err := MySQLConfigFor(creds, Overrides{Host: c.ip, Port: "3306", SSLMode: "verify-full"}, PoolLimits{StatementTimeout: time.Hour}, false)
	if err != nil {
		t.Fatal(err)
	}
	if config.Net != mysqlkeepalive.DialName {
		t.Fatalf("the config dials %q, not the dead-peer dialer", config.Net)
	}
	connector, err := mysql.NewConnector(config)
	if err != nil {
		t.Fatal(err)
	}
	db := sql.OpenDB(connector)
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(context.Background(), "SELECT 1"); err != nil {
		t.Fatalf("warm the pool: %v", err)
	}
	return db
}

func requireMySQLGivesUp(t *testing.T, call func() error) {
	t.Helper()
	started := time.Now()
	done := make(chan error, 1)
	go func() { done <- call() }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a call to a vanished server succeeded")
		}
		t.Logf("gave up after %s: %v", time.Since(started).Round(time.Second), err)
	case <-time.After(mysqlVanishedBound):
		t.Fatalf("still waiting on the vanished server after %s", mysqlVanishedBound)
	}
}

// EXC-1043, bytes sent to a server that vanished: the pool's socket gives up
// in about 25 s, not the kernel's 16 minutes.
func TestIntegration_AMySQLPoolGivesUpOnAServerThatVanishedUnderASend(t *testing.T) {
	db := startCuttableMySQL(t)
	pool := db.pool(t)
	db.cut(t)
	requireMySQLGivesUp(t, func() error {
		_, err := pool.ExecContext(context.Background(), "SELECT 1")
		return err
	})
}

// EXC-1043, a statement already running when the server vanishes: only the
// probes watch that socket.
func TestIntegration_AMySQLPoolGivesUpOnAServerThatVanishedDuringAStatement(t *testing.T) {
	db := startCuttableMySQL(t)
	pool := db.pool(t)
	running := make(chan error, 1)
	go func() {
		_, err := pool.ExecContext(context.Background(), "SELECT SLEEP(600)")
		running <- err
	}()
	time.Sleep(3 * time.Second)
	db.cut(t)
	requireMySQLGivesUp(t, func() error { return <-running })
}
