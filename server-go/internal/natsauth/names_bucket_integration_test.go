//go:build integration

package natsauth

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerstart"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

const (
	adminUser      = "bus-admin"
	adminSecret    = "admin-secret"
	watcherPass    = "watcher-secret"
	opTimeout      = 4 * time.Second
	alphaKey       = "documentdb.cdc.alpha.cdc_documentdb"
	betaKey        = "documentdb.cdc.beta.cdc_documentdb"
	namesPayload   = `{"names":{"1":"orders"}}`
	offsetAlphaKey = "cdc.alpha.shop"
	offsetBetaKey  = "cdc.beta.shop"
	betaPayload    = `{"names":{"9":"secret"}}`
)

// watcherPerms is what a watcher of the project holds when it follows the MySQL schema "shop".
func watcherPerms(t *testing.T, project string) Permissions {
	t.Helper()
	perms, err := TenantWatcherPermissions(project, testStream, "shop")
	if err != nil {
		t.Fatalf("permissions of %s: %v", project, err)
	}
	return perms
}

func quoted(subjects []string) string {
	items := make([]string, len(subjects))
	for i, subject := range subjects {
		items[i] = fmt.Sprintf("%q", subject)
	}
	return "[" + strings.Join(items, ", ") + "]"
}

// serverConfig makes the bus enforce exactly what PermissionsFor hands out; the admin plays provisioning.
func serverConfig(t *testing.T, projects ...string) string {
	t.Helper()
	var users strings.Builder
	fmt.Fprintf(&users, "    {user: %q, password: %q}\n", adminUser, adminSecret)
	for _, project := range projects {
		principal := TenantWatcherPrincipal(project)
		perms := watcherPerms(t, project)
		fmt.Fprintf(&users, "    {user: %q, password: %q, permissions: {publish: {allow: %s}, subscribe: {allow: %s}}}\n",
			principal, watcherPass, quoted(perms.Publish), quoted(perms.Subscribe))
	}
	return "port: 4222\njetstream: {store_dir: \"/tmp/js\"}\nauthorization {\n  users = [\n" + users.String() + "  ]\n}\n"
}

func startScopedBus(t *testing.T, projects ...string) string {
	t.Helper()
	ctx := context.Background()
	if err := imagepull.EnsureLocal(ctx, testimages.NATS210Alpine); err != nil {
		t.Fatal(err)
	}
	container, err := containerstart.Start(ctx, func() (testcontainers.Container, error) {
		return testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
			ContainerRequest: testcontainers.ContainerRequest{
				Image:        testimages.NATS210Alpine,
				ExposedPorts: []string{"4222/tcp"},
				Cmd:          []string{"-c", "/etc/nats.conf"},
				Files: []testcontainers.ContainerFile{{
					Reader: strings.NewReader(serverConfig(t, projects...)), ContainerFilePath: "/etc/nats.conf", FileMode: 0o644,
				}},
				WaitingFor: wait.ForLog("Server is ready").WithStartupTimeout(60 * time.Second),
			},
			Started: true,
		})
	}, containerstart.Terminate)
	if err != nil {
		t.Fatalf("start nats: %v", err)
	}
	t.Cleanup(func() { _ = container.Terminate(ctx) })
	endpoint, err := container.PortEndpoint(ctx, "4222/tcp", "nats")
	if err != nil {
		t.Fatalf("nats endpoint: %v", err)
	}
	return endpoint
}

func jetStreamOf(t *testing.T, url, user, secret, inbox string) jetstream.JetStream {
	t.Helper()
	options := []nats.Option{nats.UserInfo(user, secret)}
	if inbox != "" {
		options = append(options, nats.CustomInboxPrefix(inbox))
	}
	conn, err := nats.Connect(url, options...)
	if err != nil {
		t.Fatalf("connect as %s: %v", user, err)
	}
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("jetstream as %s: %v", user, err)
	}
	return js
}

func watcherBucket(t *testing.T, url, project, bucket string) jetstream.KeyValue {
	t.Helper()
	perms := watcherPerms(t, project)
	js := jetStreamOf(t, url, TenantWatcherPrincipal(project), watcherPass, perms.InboxPrefix)
	ctx, cancel := context.WithTimeout(context.Background(), opTimeout)
	defer cancel()
	kv, err := js.KeyValue(ctx, bucket)
	if err != nil {
		t.Fatalf("%s cannot open %s: %v", project, bucket, err)
	}
	return kv
}

type namesFixture struct {
	url          string
	adminKV      jetstream.KeyValue
	alpha        jetstream.KeyValue
	offsets      jetstream.KeyValue
	offsetsAdmin jetstream.KeyValue
	watcherJS    jetstream.JetStream
}

func opContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), opTimeout)
}

func newNamesFixture(t *testing.T) namesFixture {
	t.Helper()
	url := startScopedBus(t, "alpha", "beta", "abc", "abcd")
	runStreamInit(t, url)
	admin := jetStreamOf(t, url, adminUser, adminSecret, "")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	adminKV, err := admin.KeyValue(ctx, NamesBucket)
	if err != nil {
		t.Fatalf("the stream init makes the names bucket: %v", err)
	}
	offsetsAdmin, err := admin.KeyValue(ctx, OffsetsBucket)
	if err != nil {
		t.Fatalf("the stream init makes the offsets bucket: %v", err)
	}
	if _, err := adminKV.Put(ctx, betaKey, []byte(betaPayload)); err != nil {
		t.Fatalf("seed beta's key: %v", err)
	}
	if _, err := offsetsAdmin.Put(ctx, offsetBetaKey, []byte(betaPayload)); err != nil {
		t.Fatalf("seed beta's offset: %v", err)
	}
	return namesFixture{url: url, adminKV: adminKV, alpha: watcherBucket(t, url, "alpha", NamesBucket),
		offsets: watcherBucket(t, url, "alpha", OffsetsBucket), offsetsAdmin: offsetsAdmin,
		watcherJS: jetStreamOf(t, url, TenantWatcherPrincipal("alpha"), watcherPass, watcherPerms(t, "alpha").InboxPrefix)}
}

func (f namesFixture) ownKeyRoundTrips(t *testing.T) {
	ctx, done := opContext()
	defer done()
	if _, err := f.alpha.Put(ctx, alphaKey, []byte(namesPayload)); err != nil {
		t.Fatalf("put own key: %v", err)
	}
	entry, err := f.alpha.Get(ctx, alphaKey)
	if err != nil || string(entry.Value()) != namesPayload {
		t.Fatalf("get own key = %v, %v", entry, err)
	}
}

func (f namesFixture) otherKeyCannotBeWritten(t *testing.T) {
	ctx, done := opContext()
	defer done()
	if _, err := f.alpha.Put(ctx, betaKey, []byte("{}")); err == nil {
		t.Fatal("alpha wrote beta's key")
	}
	readCtx, readDone := opContext()
	defer readDone()
	entry, err := f.adminKV.Get(readCtx, betaKey)
	if err != nil || string(entry.Value()) != betaPayload {
		t.Fatalf("beta's key changed: %v, %v", entry, err)
	}
}

func (f namesFixture) otherKeyCannotBeRead(t *testing.T) {
	ctx, done := opContext()
	defer done()
	if entry, err := f.alpha.Get(ctx, betaKey); err == nil {
		t.Fatalf("alpha read beta's map: %s", entry.Value())
	}
}

func (f namesFixture) bucketsCannotBeCreatedOrDeleted(t *testing.T) {
	perms := watcherPerms(t, "alpha")
	js := jetStreamOf(t, f.url, TenantWatcherPrincipal("alpha"), watcherPass, perms.InboxPrefix)
	ctx, done := opContext()
	defer done()
	if _, err := js.CreateKeyValue(ctx, jetstream.KeyValueConfig{Bucket: "STOLEN"}); err == nil {
		t.Fatal("a watcher created a bucket")
	}
	if err := js.DeleteKeyValue(ctx, NamesBucket); err == nil {
		t.Fatal("a watcher deleted the names bucket")
	}
}

func (f namesFixture) mysqlOffsetStaysWithinItsProject(t *testing.T) {
	ctx, done := opContext()
	defer done()
	if _, err := f.offsets.Put(ctx, offsetAlphaKey, []byte(namesPayload)); err != nil {
		t.Fatalf("put own offset: %v", err)
	}
	if entry, err := f.offsets.Get(ctx, offsetAlphaKey); err != nil || string(entry.Value()) != namesPayload {
		t.Fatalf("get own offset = %v, %v", entry, err)
	}
	deniedCtx, deniedDone := opContext()
	defer deniedDone()
	if _, err := f.offsets.Put(deniedCtx, offsetBetaKey, []byte("{}")); err == nil {
		t.Fatal("alpha wrote beta's offset")
	}
	readCtx, readDone := opContext()
	defer readDone()
	if entry, err := f.offsets.Get(readCtx, offsetBetaKey); err == nil {
		t.Fatalf("alpha read beta's offset: %s", entry.Value())
	}
}

func TestScopedWatchersShareTheNamesBucketButNotEachOthersKeys(t *testing.T) {
	fixture := newNamesFixture(t)

	t.Run("a watcher saves and loads its own key", fixture.ownKeyRoundTrips)
	t.Run("it cannot write another project's key", fixture.otherKeyCannotBeWritten)
	t.Run("it cannot read another project's key", fixture.otherKeyCannotBeRead)
	t.Run("it cannot create or delete a bucket", fixture.bucketsCannotBeCreatedOrDeleted)
	t.Run("a mysql watcher's offset stays within its project", fixture.mysqlOffsetStaysWithinItsProject)
	t.Run("a rollup publish cannot wipe another project's keys", fixture.rollupCannotWipeAnotherProject)
	t.Run("one project cannot fill the offsets bucket for the others", fixture.oneProjectCannotFillTheOffsetsBucket)
	t.Run("writes stay within the exact key and a small size", fixture.writesStayWithinTheKeyAndTheSize)
}
