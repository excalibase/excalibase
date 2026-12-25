//go:build integration

package service

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	_ "github.com/lib/pq"
	"github.com/moby/moby/api/types/container"
	"github.com/testcontainers/testcontainers-go"
	tcexec "github.com/testcontainers/testcontainers-go/exec"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	excschema "github.com/excalibase/provisioning-poc/internal/schema"
	"github.com/excalibase/provisioning-poc/internal/testutil"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerexec"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerstart"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgready"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

const (
	pgData         = "/var/lib/postgresql/data"
	smallDiskBytes = 400 << 20
)

// smallDiskKube is a cluster of one real Postgres whose data directory is a small disk. Exec runs in the
// container; a cluster write applies the read-only parameter and reloads, as CloudNativePG does.
type smallDiskKube struct {
	*k8s.MockClient
	t       *testing.T
	pg      *postgres.PostgresContainer
	scripts atomic.Int64
}

func (k *smallDiskKube) run(ctx context.Context, cmd []string) (string, error) {
	code, out, err := containerexec.Run(ctx, k.pg, cmd, tcexec.WithUser("postgres"))
	if err == nil && code != 0 {
		err = fmt.Errorf("exit %d: %s", code, out)
	}
	return out, err
}

func (k *smallDiskKube) ExecInPod(ctx context.Context, _, _, _ string, cmd []string) (string, error) {
	return k.run(ctx, cmd)
}

func (k *smallDiskKube) ExecInPodStdin(ctx context.Context, _, _, _ string, cmd []string, stdin string) (string, error) {
	// A file for each call: one shared name had psql run the script of another call.
	script := fmt.Sprintf("/tmp/script-%d.sql", k.scripts.Add(1))
	if err := k.pg.CopyToContainer(ctx, []byte(stdin), script, 0o644); err != nil {
		return "", err
	}
	args := append([]string{}, cmd...)
	args[len(args)-1] = script
	return k.run(ctx, args)
}

func (k *smallDiskKube) UpdateCRD(ctx context.Context, gvr schema.GroupVersionResource, namespace string, obj *unstructured.Unstructured) error {
	if err := k.MockClient.UpdateCRD(ctx, gvr, namespace, obj); err != nil {
		return err
	}
	change := "ALTER SYSTEM RESET default_transaction_read_only"
	if _, held := k8s.ReadDiskReadOnly(obj); held {
		change = "ALTER SYSTEM SET default_transaction_read_only = on"
	}
	_, err := k.run(ctx, []string{"psql", "-U", "postgres", "-v", "ON_ERROR_STOP=1", "-c", change, "-c", "SELECT pg_reload_conf()"})
	return err
}

// The guard looks into the files beside its own look, so two scripts are under way at once: each must be
// the one its caller gave.
func TestTheSmallDiskClusterRunsEachScriptItWasGiven(t *testing.T) {
	ctx := context.Background()
	pg, _ := startSmallDiskPostgres(t)
	kube := &smallDiskKube{MockClient: k8s.NewMockClient(), t: t, pg: pg}
	var callers sync.WaitGroup
	for caller := range 8 {
		callers.Add(1)
		go func() {
			defer callers.Done()
			for round := range 5 {
				mine := fmt.Sprintf("caller-%d-round-%d", caller, round)
				out, err := kube.ExecInPodStdin(ctx, "", "", "", []string{"psql", "-U", "postgres", "-qtA", "-f", "-"}, `\echo `+mine+"\n")
				if err != nil || strings.TrimSpace(out) != mine {
					t.Errorf("gave %s, ran %q: %v", mine, strings.TrimSpace(out), err)
				}
			}
		}()
	}
	callers.Wait()
}

// startSmallDiskPostgres is the database and a connection as the customer's login, which owns the table.
func startSmallDiskPostgres(t *testing.T) (*postgres.PostgresContainer, *sql.DB) {
	t.Helper()
	return startDiskPostgres(t, smallDiskBytes)
}

func startDiskPostgres(t *testing.T, diskBytes int) (*postgres.PostgresContainer, *sql.DB) {
	t.Helper()
	ctx := context.Background()
	password := testutil.FixturePassword("diskguard")
	if err := imagepull.EnsureLocal(ctx, testimages.Postgres17Alpine); err != nil {
		t.Fatal(err)
	}
	pg, err := containerstart.Start(ctx, func() (*postgres.PostgresContainer, error) {
		return postgres.Run(ctx, testimages.Postgres17Alpine,
			postgres.WithDatabase("app"), postgres.WithUsername("postgres"), postgres.WithPassword(password), pgready.Wait(),
			testcontainers.WithHostConfigModifier(func(host *container.HostConfig) {
				host.Tmpfs = map[string]string{pgData: fmt.Sprintf("rw,size=%d", diskBytes)}
			}),
			testcontainers.WithCmdArgs("-c", "max_wal_size=64MB", "-c", "min_wal_size=32MB", "-c", "wal_keep_size=0"))
	}, containerstart.Terminate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pg.Terminate(ctx) })
	dsn, err := pg.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	appPassword := testutil.FixturePassword("diskguard-app")
	containerexec.Must(ctx, t, pg, []string{"psql", "-U", "postgres", "-d", "app", "-v", "ON_ERROR_STOP=1",
		"-c", "CREATE ROLE excalibase_app LOGIN PASSWORD '" + appPassword + "'", "-c", "GRANT ALL ON SCHEMA public TO excalibase_app"})
	customer, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	customer.User = url.UserPassword("excalibase_app", appPassword)
	db, err := sql.Open("postgres", customer.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return pg, db
}

// fill writes until the database refuses, and returns why it did.
func fill(ctx context.Context, db *sql.DB) <-chan error {
	return fillWith(ctx, db, `INSERT INTO filler SELECT repeat(md5(random()::text), 1000) FROM generate_series(1, 40)`)
}

func fillWith(ctx context.Context, db *sql.DB, insert string) <-chan error {
	refused := make(chan error, 1)
	go func() {
		for {
			if _, err := db.ExecContext(ctx, insert); err != nil {
				refused <- err
				return
			}
			time.Sleep(500 * time.Millisecond)
		}
	}()
	return refused
}

// fillUntilRefused writes while the guard looks, and fails unless the database refused before its disk was full.
func fillUntilRefused(ctx context.Context, t *testing.T, db *sql.DB, check func()) {
	t.Helper()
	writing, stopWriting := context.WithTimeout(ctx, 5*time.Minute)
	defer stopWriting()
	awaitRefusal(t, fill(writing, db), check)
}

func awaitRefusal(t *testing.T, refused <-chan error, check func()) {
	t.Helper()
	var why error
	for why == nil {
		select {
		case why = <-refused:
		case <-time.After(300 * time.Millisecond):
			check()
		}
	}
	// The writer is refused, or ended as a transaction still writing; anything else is the disk or a crash.
	text := why.Error()
	if !strings.Contains(text, "read-only transaction") && !strings.Contains(text, "administrator command") {
		t.Fatalf("the disk filled before the database turned read-only: %v", why)
	}
}

func TestAFillingDiskLeavesTheDatabaseUpAndReadable(t *testing.T) {
	ctx := context.Background()
	pg, db := startSmallDiskPostgres(t)
	svc, _, mock := setupClusterChangeTest(t)
	svc.k8sClient = &smallDiskKube{MockClient: mock, t: t, pg: pg}
	if _, err := db.ExecContext(ctx, `CREATE TABLE filler (payload text); ALTER TABLE filler ALTER payload SET STORAGE EXTERNAL`); err != nil {
		t.Fatal(err)
	}
	guard := NewDiskGuard(svc, NewAlertingService(t.TempDir()), nil)
	inst, err := svc.store.FindByProjectID(testOpsDB)
	if err != nil {
		t.Fatal(err)
	}
	check := func() {
		t.Helper()
		if err := guard.Check(ctx, inst); err != nil {
			t.Fatalf("check: %v", err)
		}
	}

	fillUntilRefused(ctx, t, db, check)
	check()

	var rows int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM filler`).Scan(&rows); err != nil || rows == 0 {
		t.Fatalf("the database is not readable: %d rows, %v", rows, err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO filler VALUES ('x')`); err == nil || !strings.Contains(err.Error(), "read-only transaction") {
		t.Fatalf("a write was not refused: %v", err)
	}
	editor := excschema.NewIntrospector()
	if got := editor.ExecuteQuery(ctx, db, `DELETE FROM filler`); !strings.Contains(got.Error, "SET TRANSACTION READ WRITE") {
		t.Fatalf("the SQL editor does not say how to delete: %q", got.Error)
	}
	// A migration runs in a transaction the Go driver opens READ WRITE; it follows the database all the same.
	if _, err := (excschema.LockPolicy{}).ExecPostgresAtomic(ctx, db, `INSERT INTO filler VALUES ('x')`); err == nil {
		t.Fatal("a migration wrote into a read-only database")
	}
	if got := editor.ExecuteQuery(ctx, db, `SET TRANSACTION READ WRITE; TRUNCATE filler`); got.Error != "" {
		t.Fatalf("the customer could not delete: %s", got.Error)
	}

	guard.now = func() time.Time { return time.Now().Add(time.Hour) }
	check()
	check()
	if _, held := k8s.ReadDiskReadOnly(opsCluster(t, mock)); held {
		t.Fatal("still read-only with room again")
	}
	// The reload is not instant.
	awaitCondition(t, "writes to come back", func() bool {
		_, err := db.ExecContext(ctx, `INSERT INTO filler VALUES ('x')`)
		return err == nil
	})
}

// planDiskLab is a real Postgres with room: a 200 MiB plan disk on a volume of 1.6 GiB.
type planDiskLab struct {
	t     *testing.T
	db    *sql.DB
	mock  *k8s.MockClient
	guard *DiskGuard
	inst  *domain.DatabaseInstance
	ahead time.Duration
}

const labPlanDisk = 200 << 20

func newPlanDiskLab(t *testing.T) *planDiskLab {
	t.Helper()
	ctx := context.Background()
	pg, db := startDiskPostgres(t, 1600<<20)
	svc, _, mock := setupClusterChangeTest(t)
	cluster := opsCluster(t, mock)
	cluster.SetAnnotations(map[string]string{k8s.DiskRoomAnnotation: "1400Mi"})
	if err := unstructured.SetNestedField(cluster.Object, "1600Mi", "spec", "storage", "size"); err != nil {
		t.Fatal(err)
	}
	if err := mock.UpdateCRD(ctx, k8s.CNPGClusterGVR, cluster.GetNamespace(), cluster); err != nil {
		t.Fatal(err)
	}
	svc.k8sClient = &smallDiskKube{MockClient: mock, t: t, pg: pg}
	lab := &planDiskLab{t: t, db: db, mock: mock, guard: NewDiskGuard(svc, NewAlertingService(t.TempDir()), nil)}
	lab.guard.now = func() time.Time { return time.Now().Add(lab.ahead) }
	var err error
	if lab.inst, err = svc.store.FindByProjectID(testOpsDB); err != nil {
		t.Fatal(err)
	}
	return lab
}

func (l *planDiskLab) check() {
	l.t.Helper()
	if err := l.guard.Check(context.Background(), l.inst); err != nil {
		l.t.Fatalf("check: %v", err)
	}
	l.guard.passes.Wait()
}

// later moves the guard's clock past the shortest hold and the wait between two looks into the files.
func (l *planDiskLab) later() { l.ahead += 11 * time.Minute }

// lookUntil looks a few times and says whether the hold came to be as wanted.
func (l *planDiskLab) lookUntil(want func(held bool) bool) bool {
	l.t.Helper()
	for range 5 {
		l.check()
		if _, held := k8s.ReadDiskReadOnly(opsCluster(l.t, l.mock)); want(held) {
			return true
		}
	}
	return false
}

// liftedAtTheNextLook moves to the guard's next look into the files and says whether it lifted the hold.
func (l *planDiskLab) liftedAtTheNextLook() bool {
	l.t.Helper()
	l.later()
	if l.lookUntil(func(held bool) bool { return !held }) {
		return true
	}
	look := l.guard.probes[l.inst.ProjectID]
	l.t.Logf("still held: the last look read %d of %d bytes as free", look.reused, look.files)
	return false
}

// A database whose volume has room is read-only when its own data reaches the plan's disk, long before
// the volume fills: here a 200 MiB plan disk on a volume of 1.6 GiB (EXC-1260).
func TestDataAtThePlanDiskMakesADatabaseWithRoomReadOnly(t *testing.T) {
	ctx := context.Background()
	const planDisk = 200 << 20
	pg, db := startDiskPostgres(t, 1600<<20)
	svc, _, mock := setupClusterChangeTest(t)
	cluster := opsCluster(t, mock)
	cluster.SetAnnotations(map[string]string{k8s.DiskRoomAnnotation: "1400Mi"})
	if err := unstructured.SetNestedField(cluster.Object, "1600Mi", "spec", "storage", "size"); err != nil {
		t.Fatal(err)
	}
	if err := mock.UpdateCRD(ctx, k8s.CNPGClusterGVR, cluster.GetNamespace(), cluster); err != nil {
		t.Fatal(err)
	}
	svc.k8sClient = &smallDiskKube{MockClient: mock, t: t, pg: pg}
	if _, err := db.ExecContext(ctx, `CREATE TABLE filler (payload text); ALTER TABLE filler ALTER payload SET STORAGE EXTERNAL`); err != nil {
		t.Fatal(err)
	}
	guard := NewDiskGuard(svc, NewAlertingService(t.TempDir()), nil)
	inst, err := svc.store.FindByProjectID(testOpsDB)
	if err != nil {
		t.Fatal(err)
	}
	check := func() {
		t.Helper()
		if err := guard.Check(ctx, inst); err != nil {
			t.Fatalf("check: %v", err)
		}
	}

	fillUntilRefused(ctx, t, db, check)

	var size int64
	if err := db.QueryRowContext(ctx, `SELECT pg_database_size('app')`).Scan(&size); err != nil {
		t.Fatalf("the database is not readable: %v", err)
	}
	if size < planDisk*8/10 || size > planDisk*13/10 {
		t.Fatalf("read-only at %d bytes of data, want about the plan's %d", size, planDisk)
	}
	editor := excschema.NewIntrospector()
	if got := editor.ExecuteQuery(ctx, db, `SET TRANSACTION READ WRITE; TRUNCATE filler`); got.Error != "" {
		t.Fatalf("the customer could not delete: %s", got.Error)
	}
	guard.now = func() time.Time { return time.Now().Add(time.Hour) }
	check()
	check()
	if _, held := k8s.ReadDiskReadOnly(opsCluster(t, mock)); held {
		t.Fatal("still read-only with room again")
	}
}

// Room inside the files lifts a hold after a DELETE, and room that cannot be used lifts it only once:
// with a fillfactor of 10 nine tenths of each page read as free and no insert may take them (EXC-1260).
func TestRoomInsideTheFilesLiftsAHoldOnARealPostgres(t *testing.T) {
	for _, fill := range []string{"100", "10"} {
		t.Run("fillfactor "+fill, func(t *testing.T) { liftByRoomInsideOnPostgres(t, fill) })
	}
}

func liftByRoomInsideOnPostgres(t *testing.T, fillfactor string) {
	ctx := context.Background()
	lab := newPlanDiskLab(t)
	if _, err := lab.db.ExecContext(ctx, `CREATE TABLE filler (payload text) WITH (fillfactor = `+fillfactor+`);
`); err != nil {
		t.Fatal(err)
	}
	lab.fillRows(ctx)
	if fillfactor == "100" {
		lab.deleteAndVacuum(ctx)
	}
	if !lab.liftedAtTheNextLook() {
		t.Fatal("still read-only though there is room inside the files")
	}
	if fillfactor == "100" {
		return
	}
	// The files grow instead of using that room, so it is held again, and stays held.
	awaitCondition(t, "writes to come back", func() bool {
		_, err := lab.db.ExecContext(ctx, `INSERT INTO filler VALUES ('x')`)
		return err == nil
	})
	lab.fillRows(ctx)
	lab.later()
	if lab.lookUntil(func(held bool) bool { return !held }) {
		t.Fatal("lifted a second time on room nothing can use")
	}
}

// A transaction older than the DELETE still sees the rows, so VACUUM keeps them and there is no room
// yet: the hold stays, and the first look after that transaction ended and VACUUM ran again lifts it.
func TestRoomAnOlderTransactionStillHoldsLiftsOnALaterLook(t *testing.T) {
	ctx := context.Background()
	lab := newPlanDiskLab(t)
	if _, err := lab.db.ExecContext(ctx, `CREATE TABLE filler (payload text)`); err != nil {
		t.Fatal(err)
	}
	lab.fillRows(ctx)
	older, err := lab.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = older.Rollback() })
	var rows int
	if err := older.QueryRowContext(ctx, `SELECT count(*) FROM filler`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	lab.deleteRows(ctx)
	lab.vacuum(ctx)
	lab.later()
	if lab.lookUntil(func(held bool) bool { return !held }) {
		t.Fatal("lifted while the deleted rows were still kept")
	}
	if err := older.Rollback(); err != nil {
		t.Fatal(err)
	}
	lab.vacuumUntilRemoved(ctx)
	if !lab.liftedAtTheNextLook() {
		t.Fatal("still read-only though the rows are gone")
	}
}

// Rows that stay in the table itself, where the fillfactor counts.
func (l *planDiskLab) fillRows(ctx context.Context) {
	l.t.Helper()
	writing, stop := context.WithTimeout(ctx, 5*time.Minute)
	defer stop()
	awaitRefusal(l.t, fillWith(writing, l.db, `INSERT INTO filler SELECT repeat(md5(random()::text), 55) FROM generate_series(1, 2000)`), l.check)
}

func (l *planDiskLab) deleteRows(ctx context.Context) {
	l.t.Helper()
	got := excschema.NewIntrospector().ExecuteQuery(ctx, l.db, `SET TRANSACTION READ WRITE; DELETE FROM filler`)
	if got.Error != "" {
		l.t.Fatalf("the customer could not delete: %s", got.Error)
	}
}

func (l *planDiskLab) vacuum(ctx context.Context) {
	l.t.Helper()
	if _, err := l.db.ExecContext(ctx, `VACUUM (TRUNCATE false) filler`); err != nil {
		l.t.Fatalf("the customer could not vacuum: %v", err)
	}
}

// VACUUM succeeds and keeps every row some snapshot may still see, an autovacuum ANALYZE's among them,
// so it is run again until none is left.
func (l *planDiskLab) vacuumUntilRemoved(ctx context.Context) {
	l.t.Helper()
	l.vacuum(ctx)
	kube := l.guard.projects.k8sClient.(*smallDiskKube)
	awaitCondition(l.t, "the deleted rows to be removed", func() bool {
		out, err := kube.run(ctx, []string{"psql", "-U", "postgres", "-d", "app", "-c", "VACUUM (VERBOSE, TRUNCATE false) filler"})
		if err != nil {
			l.t.Fatalf("vacuum: %v", err)
		}
		// One report for the table and one for its TOAST table: none may keep a row.
		const kept = " are dead but not yet removable"
		return strings.Contains(out, kept) && strings.Count(out, kept) == strings.Count(out, ", 0"+kept)
	})
}

func (l *planDiskLab) deleteAndVacuum(ctx context.Context) {
	l.t.Helper()
	l.deleteRows(ctx)
	l.vacuumUntilRemoved(ctx)
}
