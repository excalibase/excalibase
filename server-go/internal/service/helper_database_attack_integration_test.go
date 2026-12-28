//go:build integration

package service

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerexec"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerstart"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgready"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

// EXC-1371: what a project's owner can do to the helper step, and what the
// step must not do to anybody.

// superusersWaiting counts our sessions still waiting on a lock in the server.
func (c *helperCase) superusersWaiting(t *testing.T) (n int) {
	t.Helper()
	const waiting = `SELECT count(*) FROM pg_stat_activity WHERE usename = 'postgres' AND wait_event_type = 'Lock'`
	if err := c.admin.QueryRow(waiting).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// holdOpen leaves a transaction of the owner open until the test ends.
func (c *helperCase) holdOpen(t *testing.T, database, statement string) (release func()) {
	t.Helper()
	tx, err := c.pg.connectTo(t, customerOwner, customerOwnerPassword, database).Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(statement); err != nil {
		t.Fatal(err)
	}
	return func() { _ = tx.Rollback() }
}

func (c *helperCase) within(t *testing.T, limit time.Duration) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- c.ensure() }()
	select {
	case err := <-done:
		return err
	case <-time.After(limit):
		t.Fatalf("the step was still running after %s", limit)
		return nil
	}
}

var openTransactions = []struct{ database, statement string }{
	{"app", "GRANT CONNECT ON DATABASE app_shadow TO other_role"},
	{"app", "ALTER DATABASE app_shadow CONNECTION LIMIT 5"},
	{"app_shadow", "ALTER SCHEMA public OWNER TO " + customerOwner},
	{"app_shadow", "DROP SCHEMA public CASCADE"},
}

// A ready helper is only read, so no open transaction can hold the step.
func (c *helperCase) openTransactionsDoNotHoldAReadyHelper(t *testing.T) {
	for _, open := range openTransactions {
		func() {
			release := c.holdOpen(t, open.database, open.statement)
			defer release()
			if err := c.within(t, 30*time.Second); err != nil {
				t.Errorf("%s: %v", open.statement, err)
			}
		}()
	}
}

// With something to write, the wait ends by itself and leaves no session behind.
func (c *helperCase) openTransactionEndsTheWrite(t *testing.T) {
	c.pg.psql(t, "GRANT CONNECT ON DATABASE app_shadow TO PUBLIC")
	release := c.holdOpen(t, "app", openTransactions[0].statement)
	defer release()
	err := c.within(t, 30*time.Second)
	if err == nil || !strings.Contains(err.Error(), "lock timeout") {
		t.Errorf("err %v", err)
	}
	if n := c.superusersWaiting(t); n != 0 {
		t.Errorf("%d sessions of ours left waiting", n)
	}
	release()
	c.mustEnsure(t)
	c.ownerAlone(t)
}

// Given up by its caller half way, the statement still ends in the server.
func (c *helperCase) givenUpLeavesNothing(t *testing.T) {
	c.pg.psql(t, "GRANT CONNECT ON DATABASE app_shadow TO PUBLIC")
	release := c.holdOpen(t, "app", openTransactions[0].statement)
	defer release()
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	if err := ensureHelperDatabase(ctx, helperRunnerOn(c.pg), "app", customerOwner); err == nil {
		t.Error("no error")
	}
	time.Sleep(6 * time.Second)
	if n := c.superusersWaiting(t); n != 0 {
		t.Errorf("%d sessions of ours left waiting", n)
	}
	release()
	c.mustEnsure(t)
}

// A session that may not write proves that a second pass writes nothing.
func (c *helperCase) secondPassWritesNothing(t *testing.T) {
	asOwner := c.pg.connectTo(t, customerOwner, customerOwnerPassword, "app_shadow")
	if _, err := asOwner.Exec("DROP SCHEMA public CASCADE; CREATE SCHEMA public"); err != nil {
		t.Fatal(err)
	}
	inner := helperRunnerOn(c.pg)
	readOnly := func(ctx context.Context, database, input string) (string, error) {
		return inner(ctx, database, "SET default_transaction_read_only = on;\n"+input)
	}
	if err := ensureHelperDatabase(context.Background(), readOnly, "app", customerOwner); err != nil {
		t.Fatal(err)
	}
}

var hostileSettings = []string{
	"role = '" + customerOwner + "'", "local_preload_libraries = 'nope'", "default_transaction_read_only = on",
	"statement_timeout = '1ms'", "lock_timeout = '1ms'", "search_path = evil, public",
}

func (c *helperCase) hostileSettingsDoNotStopIt(t *testing.T) {
	// From a database none of the settings are on, so the test can still sign in.
	asOwner := c.pg.connectTo(t, customerOwner, customerOwnerPassword, "postgres")
	set := func(statement string) {
		t.Helper()
		if _, err := asOwner.Exec(statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	for _, database := range []string{"app", "app_shadow"} {
		for _, setting := range hostileSettings {
			set("ALTER DATABASE " + database + " SET " + setting)
			// Something to write, so the setting meets a write too.
			c.pg.psqlIn(t, "postgres", "GRANT CONNECT ON DATABASE app_shadow TO PUBLIC")
			if err := c.ensure(); err != nil {
				t.Errorf("%s SET %s: %v", database, setting, err)
			}
			set("ALTER DATABASE " + database + " RESET ALL")
		}
	}
	set("ALTER DATABASE app_shadow ALLOW_CONNECTIONS false")
	c.mustEnsure(t)
	c.ownerAlone(t)
	if !scanBool(t, c.admin, `SELECT datallowconn FROM pg_database WHERE datname = 'app_shadow'`) {
		t.Error("still closed to connections")
	}
}

func TestHelperDatabaseAgainstItsOwner(t *testing.T) {
	for _, image := range []string{testimages.Postgres14, testimages.Postgres17} {
		t.Run(image, func(t *testing.T) {
			c := newHelperCase(t, image)
			c.mustEnsure(t)
			t.Run("open transactions, nothing to write", c.openTransactionsDoNotHoldAReadyHelper)
			t.Run("open transaction, something to write", c.openTransactionEndsTheWrite)
			t.Run("given up by its caller", c.givenUpLeavesNothing)
			t.Run("a second pass writes nothing", c.secondPassWritesNothing)
			t.Run("hostile database settings", c.hostileSettingsDoNotStopIt)
		})
	}
}

// Two projects on one host through the real pass and the real engine client:
// the first one's owner holds a lock, the second still gets its helper.
func TestOneProjectsLockDoesNotHoldUpTheOthersHelper(t *testing.T) {
	docker, err := provisioner.NewRealDockerClient(provisioner.DockerClientOptions{})
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]*helperCase{"proj-a": newHelperCase(t, testimages.Postgres17), "proj-b": newHelperCase(t, testimages.Postgres17)}
	store, err := storage.NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for id, c := range cases {
		if err := store.Create(&domain.DatabaseInstance{ProjectID: id, Namespace: c.pg.container.GetContainerID(),
			DBType: domain.PostgreSQL, Status: string(domain.StatusActive), DatabaseName: "app", Username: customerOwner,
			DeploymentMode: domain.ModeDocker}); err != nil {
			t.Fatal(err)
		}
	}
	listed, err := store.FindAll()
	if err != nil {
		t.Fatal(err)
	}
	first, second := cases[listed[0].ProjectID], cases[listed[1].ProjectID]
	first.mustEnsure(t)
	first.pg.psql(t, "GRANT CONNECT ON DATABASE app_shadow TO PUBLIC")
	release := first.holdOpen(t, "app", openTransactions[0].statement)
	defer release()
	svc := NewProvisioningService(store, provisioner.NewFactory(), nil)
	svc.SetDockerClient(docker)

	done := make(chan []error, 1)
	go func() { done <- svc.ReconcileHelperDatabases(context.Background()) }()
	select {
	case failed := <-done:
		if len(failed) != 1 {
			t.Errorf("failed %v", failed)
		}
	case <-time.After(60 * time.Second):
		t.Fatal("the pass was still held by the first project's open transaction")
	}
	if !scanBool(t, second.admin, `SELECT EXISTS (SELECT FROM pg_database WHERE datname = 'app_shadow')`) {
		t.Error("the second project has no helper")
	}
}

// startSmallDisk is a server whose whole data directory is a small disk.
func startSmallDisk(t *testing.T) *rolePostgres {
	t.Helper()
	ctx := context.Background()
	image := testimages.Postgres17
	if err := imagepull.EnsureLocal(ctx, image); err != nil {
		t.Fatal(err)
	}
	container, err := containerstart.Start(ctx, func() (*postgres.PostgresContainer, error) {
		return postgres.Run(ctx, image, postgres.WithDatabase("app"), postgres.WithUsername("postgres"),
			postgres.WithPassword("p"), pgready.Wait(),
			testcontainers.WithTmpfs(map[string]string{"/var/lib/postgresql/data": "rw,size=200m"}))
	}, containerstart.Terminate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = container.Terminate(context.Background()) })
	host, err := container.Host(ctx)
	if err != nil {
		t.Fatal(err)
	}
	port, err := container.MappedPort(ctx, "5432/tcp")
	if err != nil {
		t.Fatal(err)
	}
	return &rolePostgres{container: container, host: host, port: port.Port()}
}

func (p *rolePostgres) shell(t *testing.T, script string) {
	t.Helper()
	code, out, err := containerexec.Run(context.Background(), p.container, []string{"sh", "-c", script})
	if err != nil || code != 0 {
		t.Fatalf("%s: %d %s %v", script, code, out, err)
	}
}

// A disk with no room left: the step says so, and the next one makes it.
func TestHelperDatabaseOnAFullDisk(t *testing.T) {
	pg := startSmallDisk(t)
	pg.psql(t, "CREATE ROLE "+customerOwner+" LOGIN")
	run := helperRunnerOn(pg)
	ensure := func() error { return ensureHelperDatabase(context.Background(), run, "app", customerOwner) }
	// All but 2 MB of what is free: less than a database takes.
	pg.shell(t, `dd if=/dev/zero of=/var/lib/postgresql/data/ballast bs=1M `+
		`count=$(($(df -Pk /var/lib/postgresql/data | awk 'NR==2{print $4}')/1024-2))`)

	err := ensure()
	if err == nil || !strings.Contains(err.Error(), "No space left") {
		t.Fatalf("err %v", err)
	}

	pg.shell(t, "rm /var/lib/postgresql/data/ballast")
	deadline := time.Now().Add(time.Minute)
	for err = ensure(); err != nil && time.Now().Before(deadline); err = ensure() {
		time.Sleep(2 * time.Second)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// The addresses in Connect say to percent-encode the password: the encoded
// form signs in, and the raw one does not.
func TestAPasswordWithSpecialCharactersSignsInPercentEncoded(t *testing.T) {
	const password = "pa/ss#wo?rd%25@x:y z"
	pg := startRolePostgresImage(t, testimages.Postgres17)
	pg.psql(t, fmt.Sprintf("CREATE ROLE %s LOGIN PASSWORD '%s'", customerOwner, password))
	signIn := func(secret string) int {
		address := fmt.Sprintf("postgresql://%s:%s@127.0.0.1:5432/app", customerOwner, secret)
		code, _, err := containerexec.Run(context.Background(), pg.container, []string{"psql", address, "-tAc", "SELECT 1"})
		if err != nil {
			t.Fatal(err)
		}
		return code
	}
	if code := signIn(url.PathEscape(password)); code == 0 {
		t.Log("PathEscape leaves @ and : as they are")
	}
	encoded := strings.NewReplacer("%", "%25", "/", "%2F", "#", "%23", "?", "%3F", "@", "%40", ":", "%3A", " ", "%20").Replace(password)
	if code := signIn(encoded); code != 0 {
		t.Errorf("encoded as the note says: exit %d", code)
	}
	if code := signIn(password); code == 0 {
		t.Error("the raw password signs in: the note is not needed")
	}
}
