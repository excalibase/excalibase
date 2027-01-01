//go:build integration

package service

import (
	"context"
	"database/sql"
	"encoding/binary"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	_ "github.com/lib/pq"
	"github.com/moby/moby/api/types/container"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/network"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/testutil"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerexec"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerstart"
	"github.com/excalibase/provisioning-poc/internal/testutil/testca"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

const sourceHost, copyHost = "full-source", "full-copy"

// asApp and asReader start a MySQL address with the user that signs in. They have names because the check of the
// image names takes such a text with a plus behind it for an image.
const asApp, asReader = "app:", "reader:"

type fullServer struct {
	c     testcontainers.Container
	addr  string
	look  []string
	parse func(string) (FullLook, error)
}

func (s fullServer) ask(ctx context.Context) (FullLook, error) {
	code, out, err := containerexec.Run(ctx, s.c, s.look)
	if err != nil || code != 0 {
		return FullLook{}, fmt.Errorf("look: exit %d %v %s", code, err, out)
	}
	return s.parse(out)
}

// read is one reading as the sampler takes it, with its second look.
func (s fullServer) read(ctx context.Context, t *testing.T) (float64, bool) {
	t.Helper()
	look, err := s.ask(ctx)
	if err != nil {
		t.Logf("%.300v", err)
		return -1, false
	}
	look = ConfirmStrangers(ctx, look, StillUnsignedAfter, func() (FullLook, error) { return s.ask(ctx) })
	metrics := &domain.DatabaseMetrics{}
	noteLook(metrics, look)
	if metrics.ConnectionsUsedPercent == nil {
		return -1, false
	}
	return *metrics.ConnectionsUsedPercent, metrics.ConnectionsHeldUnsigned
}

func (s fullServer) until(ctx context.Context, t *testing.T, what string, want func(float64, bool) bool) {
	t.Helper()
	var share float64
	var strangers bool
	for end := time.Now().Add(90 * time.Second); time.Now().Before(end); time.Sleep(500 * time.Millisecond) {
		if share, strangers = s.read(ctx, t); want(share, strangers) {
			return
		}
	}
	t.Fatalf("%s: share %v strangers %v", what, share, strangers)
}

func calm(share float64, strangers bool) bool { return share >= 0 && share < 50 && !strangers }

func toldOfStrangers(share float64, strangers bool) bool { return share >= 90 && strangers }

func startFull(ctx context.Context, t *testing.T, req testcontainers.ContainerRequest, port string) (testcontainers.Container, string) {
	t.Helper()
	if err := imagepull.EnsureLocal(ctx, req.Image); err != nil {
		t.Fatal(err)
	}
	c, err := containerstart.Start(ctx, func() (testcontainers.Container, error) {
		return testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{ContainerRequest: req, Started: true})
	}, containerstart.Terminate)
	testcontainers.CleanupContainer(t, c)
	if err != nil {
		t.Fatalf("start %s: %v", req.Image, err)
	}
	endpoint, err := c.PortEndpoint(ctx, port, "")
	if err != nil {
		t.Fatal(err)
	}
	return c, endpoint
}

// idleConnections opens sockets that send nothing, until the returned func closes them.
func idleConnections(t *testing.T, addr string, n int) func() {
	t.Helper()
	var held []net.Conn
	for i := 0; i < n; i++ {
		if c, err := net.DialTimeout("tcp", addr, 5*time.Second); err == nil {
			held = append(held, c)
		}
	}
	return closeAll(held)
}

// unfinishedLogins name a user and then do not answer the password request.
func unfinishedLogins(t *testing.T, addr string, n int) func() {
	t.Helper()
	var held []net.Conn
	for i := 0; i < n; i++ {
		c, err := net.DialTimeout("tcp", addr, 5*time.Second)
		if err != nil {
			continue
		}
		// protocol 3.0, then the parameters, as every client starts
		body := append(binary.BigEndian.AppendUint32(nil, 3<<16), "user\x00app\x00database\x00postgres\x00\x00"...)
		if _, err := c.Write(append(binary.BigEndian.AppendUint32(nil, uint32(len(body)+4)), body...)); err != nil {
			t.Log(err)
		}
		held = append(held, c)
	}
	return closeAll(held)
}

func closeAll(held []net.Conn) func() {
	return func() {
		for _, c := range held {
			_ = c.Close()
		}
	}
}

// farAway is the server behind a network path with a round trip of rtt.
func farAway(t *testing.T, target string, rtt time.Duration) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			client, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				time.Sleep(rtt / 2)
				server, err := net.DialTimeout("tcp", target, 5*time.Second)
				if err != nil {
					_ = client.Close()
					return
				}
				go copyLate(client, server, rtt/2)
				copyLate(server, client, rtt/2)
			}()
		}
	}()
	return l.Addr().String()
}

// copyLate passes on what src says, each piece a delay after it was said.
func copyLate(dst, src net.Conn, delay time.Duration) {
	type piece struct {
		at time.Time
		b  []byte
	}
	pieces := make(chan piece, 4096)
	go func() {
		defer close(pieces)
		for {
			b := make([]byte, 8192)
			n, err := src.Read(b)
			if n > 0 {
				pieces <- piece{time.Now().Add(delay), b[:n]}
			}
			if err != nil {
				return
			}
		}
	}()
	for p := range pieces {
		time.Sleep(time.Until(p.at))
		if _, err := dst.Write(p.b); err != nil {
			break
		}
	}
	time.Sleep(delay)
	_ = dst.Close()
	_ = src.Close()
	for range pieces {
	}
}

// busyApp is an application with many workers that keep trying and keep what they get.
func busyApp(workers int, login func(context.Context) (func(), error)) func() {
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for ctx.Err() == nil {
				if release, err := login(ctx); err == nil {
					<-ctx.Done()
					release()
					return
				}
				time.Sleep(5 * time.Millisecond)
			}
		}()
	}
	return func() { cancel(); wg.Wait() }
}

func neverStrangers(ctx context.Context, t *testing.T, s fullServer) {
	t.Helper()
	s.until(ctx, t, "own app fills it", func(share float64, _ bool) bool { return share >= 90 })
	for i := 0; i < 12; i++ {
		if share, strangers := s.read(ctx, t); strangers {
			t.Fatalf("the customer's own app is called strangers at %v%%", share)
		}
	}
}

func TestARealFullServerSaysWhoFillsIt(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 14*time.Minute)
	defer cancel()
	for name, image := range map[string]string{"Postgres14": testimages.Postgres14, "Postgres17": testimages.Postgres17, "Postgres18": testimages.Postgres18} {
		t.Run(name, func(t *testing.T) { aFullPostgres(ctx, t, image) })
	}
	t.Run("MySQL", func(t *testing.T) { aFullMySQL(ctx, t) })
}

func aFullPostgres(ctx context.Context, t *testing.T, image string) {
	password := testutil.FixturePassword("full-postgres")
	certificate := testca.New(t, "full").Issue(t, "localhost")
	c, addr := startFull(ctx, t, testcontainers.ContainerRequest{Image: image, ExposedPorts: []string{"5432/tcp"},
		Env: map[string]string{"POSTGRES_PASSWORD": password},
		Files: []testcontainers.ContainerFile{
			{Reader: strings.NewReader(certificate.CertPEM), ContainerFilePath: "/server.crt", FileMode: 0o644},
			{Reader: strings.NewReader(certificate.KeyPEM), ContainerFilePath: "/server.key", FileMode: 0o644}},
		Entrypoint: []string{"sh", "-c", "cp /server.key /tmp/server.key && chown postgres /tmp/server.key && chmod 600 /tmp/server.key && " +
			"exec docker-entrypoint.sh postgres -c max_connections=60 -c ssl=on -c ssl_cert_file=/server.crt -c ssl_key_file=/tmp/server.key"},
		WaitingFor: wait.ForLog("database system is ready to accept connections").WithOccurrence(2).WithStartupTimeout(3 * time.Minute)}, "5432/tcp")
	s := fullServer{c, addr, PostgresLookCommand(), ParsePostgresLook}
	containerexec.Must(ctx, t, c, []string{"psql", "-U", "postgres", "-c", "CREATE ROLE app LOGIN PASSWORD '" + password + "'"})
	login := sqlLogin(t, "postgres", "postgres://app:"+password+"@"+addr+"/postgres?sslmode=disable&connect_timeout=3")
	s.until(ctx, t, "calm", calm)

	release := idleConnections(t, addr, 250)
	s.until(ctx, t, "idle connections", toldOfStrangers)
	release()
	s.until(ctx, t, "calm again", calm)

	var own []func()
	for i := 0; i < 20; i++ {
		done, err := login(ctx)
		if err != nil {
			t.Fatal(err)
		}
		own = append(own, done)
	}
	release = unfinishedLogins(t, addr, 200)
	s.until(ctx, t, "unfinished logins beside 20 of the customer", toldOfStrangers)
	release()
	for _, done := range own {
		done()
	}
	s.until(ctx, t, "calm again", calm)

	stop := busyApp(200, login)
	neverStrangers(ctx, t, s)
	stop()
	s.until(ctx, t, "calm again", calm)

	// Far away, with TLS, a login is on its way for a second: most places wait for their login at any one look.
	far := sqlLogin(t, "postgres", "postgres://app:"+password+"@"+farAway(t, addr, 150*time.Millisecond)+"/postgres?sslmode=require&connect_timeout=20")
	defer busyApp(200, far)()
	neverStrangers(ctx, t, s)
}

func mysqlRequest(t *testing.T, password, host, serverID, network string) testcontainers.ContainerRequest {
	t.Helper()
	return testcontainers.ContainerRequest{Image: testimages.MySQL84, ExposedPorts: []string{"3306/tcp"},
		Env: map[string]string{"MYSQL_ROOT_PASSWORD": password}, Networks: []string{network},
		NetworkAliases: map[string][]string{network: {host}}, ConfigModifier: func(c *container.Config) { c.Hostname = host },
		// The credentials file and the admin port are as MOCO sets them up.
		Entrypoint: []string{"sh", "-c", "mkdir -p /mysql-credentials && printf '[client]\\nuser=root\\npassword=" + password +
			"\\n' > " + provisioner.MOCOAdminDefaultsFile + " && exec docker-entrypoint.sh mysqld --max-connections=100" +
			" --connect-timeout=300 --server-id=" + serverID + " --admin-address=" + host},
		WaitingFor: wait.ForLog("ready for connections.*port: 3306 ").AsRegexp().WithStartupTimeout(8 * time.Minute)}
}

// sqlLogin signs in and keeps the connection until it is released.
func sqlLogin(t *testing.T, driver, dsn string) func(context.Context) (func(), error) {
	t.Helper()
	db, err := sql.Open(driver, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return func(ctx context.Context) (func(), error) {
		conn, err := db.Conn(ctx)
		if err != nil {
			return nil, err
		}
		return func() { _ = conn.Close() }, nil
	}
}

func aFullMySQL(ctx context.Context, t *testing.T) {
	password := testutil.FixturePassword("full-mysql")
	net, err := network.New(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = net.Remove(context.Background()) })
	source, sourceAddr := startFull(ctx, t, mysqlRequest(t, password, sourceHost, "1", net.Name), "3306/tcp")
	replica, replicaAddr := startFull(ctx, t, mysqlRequest(t, password, copyHost, "2", net.Name), "3306/tcp")
	root := func(c testcontainers.Container, statements string) string {
		t.Helper()
		return containerexec.Must(ctx, t, c, []string{"mysql", "--defaults-extra-file=" + provisioner.MOCOAdminDefaultsFile,
			"--batch", "--skip-column-names", "-e", statements})
	}
	primary := fullServer{source, sourceAddr, mysqlLookCommand(), parseMySQLLook}

	t.Run("primary", func(t *testing.T) {
		root(source, "CREATE USER app IDENTIFIED BY '"+password+"'")
		primary.until(ctx, t, "calm", calm)
		release := idleConnections(t, sourceAddr, 110)
		primary.until(ctx, t, "idle connections", toldOfStrangers)
		release()
		primary.until(ctx, t, "calm again", calm)
		stop := busyApp(200, sqlLogin(t, "mysql", asApp+password+"@tcp("+sourceAddr+")/?timeout=3s"))
		neverStrangers(ctx, t, primary)
		stop()
		primary.until(ctx, t, "calm again", calm)
		far := asApp + password + "@tcp(" + farAway(t, sourceAddr, 150*time.Millisecond) + ")/?timeout=20s&tls=skip-verify"
		defer busyApp(200, sqlLogin(t, "mysql", far))()
		neverStrangers(ctx, t, primary)
	})

	t.Run("copy", func(t *testing.T) {
		root(replica, "CHANGE REPLICATION SOURCE TO SOURCE_HOST='"+sourceHost+"', SOURCE_USER='root', SOURCE_PASSWORD='"+password+
			"', GET_SOURCE_PUBLIC_KEY=1; START REPLICA; CREATE USER reader IDENTIFIED BY '"+password+"'")
		if status := root(replica, "SELECT COUNT(*) FROM performance_schema.processlist WHERE user='system user'"); strings.TrimSpace(status) == "0" {
			t.Fatal("the copy runs no replication threads")
		}
		copied := fullServer{replica, replicaAddr, mysqlLookCommand(), parseMySQLLook}
		copied.until(ctx, t, "a copy nobody uses", func(share float64, strangers bool) bool { return share == 0 && !strangers })
		login := sqlLogin(t, "mysql", asReader+password+"@tcp("+replicaAddr+")/?timeout=3s")
		for i := 0; i < 85; i++ {
			done, err := login(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer done()
		}
		if share, strangers := copied.read(ctx, t); share != 85 || strangers {
			t.Fatalf("85 of 100 places on a copy read as %v%%, strangers %v", share, strangers)
		}
	})
}
