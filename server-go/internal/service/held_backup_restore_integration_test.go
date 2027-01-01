//go:build integration

package service

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/pgroles"
	"github.com/excalibase/provisioning-poc/internal/pgscram"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerexec"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

// EXC-944 on a real single-host Postgres: the held dump of one database is loaded through the restore command into a
// NEW database as its owner; the source database is untouched; an input that is not a dump fails and says so.
//
// Run: go test -tags=integration ./internal/service/ -run TestAHeldPostgresBackupLoadsIntoANewDatabase -v
func TestAHeldPostgresBackupLoadsIntoANewDatabase(t *testing.T) {
	docker, err := provisioner.NewRealDockerClient(provisioner.DockerClientOptions{})
	if err != nil {
		t.Skipf("no docker daemon available: %v", err)
	}
	pg := startRolePostgresImage(t, testimages.Postgres17)
	pg.psql(t, "CREATE TABLE kept (id int PRIMARY KEY, note text); INSERT INTO kept SELECT g, md5(random()::text) FROM generate_series(1, 2000) g")
	pg.psql(t, "CREATE TABLE marked (id int); COMMENT ON TABLE marked IS '"+heldInjectionSlot+"'")
	pg.psql(t, "CREATE EXTENSION pg_trgm")
	pg.psql(t, "CREATE EXTENSION pg_stat_statements")
	pg.psql(t, "ALTER SYSTEM SET log_statement = 'all'")
	pg.psql(t, "SELECT pg_reload_conf()")
	pg.psql(t, "CREATE ROLE owner_restored LOGIN")
	for _, name := range []string{"restored", "restored_hostile", "restored_cut", "restored_fresh"} {
		pg.psql(t, "CREATE DATABASE "+name+" OWNER owner_restored")
	}
	prepareLikeThePlatform(t, pg, "app", "postgres")
	for _, name := range []string{"restored", "restored_hostile", "restored_cut", "restored_fresh"} {
		prepareLikeThePlatform(t, pg, name, "owner_restored")
		if name != "restored_fresh" {
			pg.psqlIn(t, name, claimTable)
		}
	}
	pg.psqlIn(t, "app", claimTable)
	pg.psqlIn(t, "app", "UPDATE excalibase_claim.shown SET number = 41")
	pg.psqlIn(t, "app", heldAppMadeObjects)
	dumper := NewContainerDumpStreamer(NewDockerStreamer(docker.RawClient()))
	f := newHeldFixture(t, true)
	f.writer.SetDumpStreamer(domain.ModeDocker, dumper)
	source := heldTestInstance(domain.ModeDocker)
	source.Namespace, source.DatabaseName = pg.container.GetContainerID(), "app"
	if err := f.writer.Write(context.Background(), source); err != nil {
		t.Fatal(err)
	}
	dump := f.uploader.body

	target := heldTestInstance(domain.ModeDocker)
	target.Namespace, target.DatabaseName, target.Username = pg.container.GetContainerID(), "restored", "owner_restored"
	run := &pgRestoreRun{pg: pg, dumper: dumper, target: target, dump: dump}

	t.Run("a garbage input fails and loads nothing", run.garbageLoadsNothing)
	t.Run("the whole dump loads, owned by the new owner", run.wholeDumpLoads)
	t.Run("the new database keeps its own number of the platform's work", run.ownNumberStays)
	t.Run("a database no number was written in yet gets no such schema from the backup", run.numberStaysOut)
	t.Run("the source database is untouched", run.sourceIsUntouched)
	t.Run("what the app role made still belongs to it and behaves as it did", run.appObjectsStayTheAppRoles)
	t.Run("a schema named like a platform one, an extension the owner cannot install", run.lookalikesAndUntrustedExtensions)
	t.Run("a volume without room refuses before anything is spooled", run.refusesWithoutRoom)
	t.Run("a dump cut part way fails even when the only errors are tolerated ones", run.cutDumpFails)
	t.Run("the load leaves no login and no file behind and never logs the login's password", run.leavesNothingBehind)
	t.Run("an archive that runs RESET ROLE and asks for superuser gains nothing", run.hostileArchiveGainsNothing)
}

// heldInjectionSlot is a table comment the hostile archive below overwrites byte for byte, as a crafted object name
// would put statements of its own into the archive (CVE-2025-8715).
var heldInjectionSlot = strings.Repeat("Z", 200)

// prepareLikeThePlatform runs on a database what provisioning runs on every one: the role setup (the schemas auth,
// excalibase and excalibase_cdc, the reserved-schema event trigger, the realtime publication) and the reader's event
// triggers, so a restore is tried against a database that has what a real new database has, not a bare one.
func prepareLikeThePlatform(t *testing.T, pg *rolePostgres, database, owner string) {
	t.Helper()
	verifier, err := pgscram.Verifier("reader-secret")
	if err != nil {
		t.Fatal(err)
	}
	pg.psqlIn(t, database, BuildProjectRoleSQL("aP", "eP", "wP", database, "cdc_watcher_pub"))
	pg.psqlIn(t, database, pgroles.ReaderRoleSQL(owner, verifier))
	pg.psqlIn(t, database, pgroles.OwnerAccessSQL(owner))
}

func (r *pgRestoreRun) cutDumpFails(t *testing.T) {
	cut := r.dump[:len(r.dump)*7/10]
	target := *r.target
	target.DatabaseName = "restored_cut"
	cutRun := &pgRestoreRun{pg: r.pg, dumper: r.dumper, target: &target, dump: cut}
	out, err := cutRun.load(cut, "m4")
	if err == nil || out != "" {
		t.Fatalf("a truncated archive must never print the mark: out %q err %v", out, err)
	}
}

func (r *pgRestoreRun) leavesNothingBehind(t *testing.T) {
	if got := r.query(t, "postgres", "SELECT count(*) FROM pg_roles WHERE rolname LIKE 'held_restore_%'"); got != "0" {
		t.Fatalf("%s throwaway logins left behind", got)
	}
	code, files, err := containerexec.Run(context.Background(), r.pg.container, []string{"sh", "-c", "find / -name 'held-restore.*' 2>/dev/null | wc -l"})
	if err != nil || code != 0 || strings.TrimSpace(files) != "0" {
		t.Fatalf("the spooled object and the work files are removed: %q %v", files, err)
	}
	logs, err := r.pg.container.Logs(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	logged, _ := io.ReadAll(logs)
	if strings.Contains(string(logged), "CREATE ROLE \"held_restore_") && strings.Contains(strings.ToUpper(string(logged)), "PASSWORD '") {
		t.Fatal("the throwaway login's password reached the server log")
	}
}

func (r *pgRestoreRun) hostileArchiveGainsNothing(t *testing.T) {
	statements := "x'; RESET ROLE; ALTER ROLE owner_restored SUPERUSER; CREATE TABLE public.escaped_proof (a int); SELECT '"
	injected := statements + strings.Repeat(" ", len(heldInjectionSlot)-len(statements))
	hostile := bytes.Replace(r.dump, []byte(heldInjectionSlot), []byte(injected), 1)
	if bytes.Equal(hostile, r.dump) {
		t.Fatal("the archive did not carry the comment to overwrite")
	}
	target := *r.target
	target.DatabaseName = "restored_hostile"
	hostileRun := &pgRestoreRun{pg: r.pg, dumper: r.dumper, target: &target, dump: hostile}
	if _, err := hostileRun.load(hostile, "m3"); err == nil {
		t.Fatal("a load whose archive asks for superuser must fail")
	}
	if got := r.query(t, "postgres", "SELECT rolsuper FROM pg_roles WHERE rolname = 'owner_restored'"); got != "f" {
		t.Fatalf("the archive made the owner superuser: rolsuper = %q", got)
	}
	if got := r.query(t, "restored_hostile", "SELECT count(*) FROM pg_tables WHERE tablename = 'escaped_proof'"); got != "0" {
		t.Fatalf("a table made after RESET ROLE exists: %s", got)
	}
}

// pgRestoreRun is one real Postgres with a held dump of its database "app" and a new, empty database to load it into.
type pgRestoreRun struct {
	pg     *rolePostgres
	dumper *ContainerDumpStreamer
	target *domain.DatabaseInstance
	dump   []byte
}

func (r *pgRestoreRun) load(body []byte, mark string) (string, error) {
	var out bytes.Buffer
	err := r.dumper.LoadDump(context.Background(), r.target, heldPgDumpFormat.restore(r.target, mark, 0), bytes.NewReader(body), &out)
	return out.String(), err
}

func (r *pgRestoreRun) query(t *testing.T, database, sqlText string) string {
	t.Helper()
	code, out, err := containerexec.Run(context.Background(), r.pg.container, []string{"psql", "-U", "postgres", "-d", database, "-tAc", sqlText})
	if err != nil || code != 0 {
		t.Fatalf("psql: exit %d %v: %s", code, err, out)
	}
	return strings.TrimSpace(out)
}

func (r *pgRestoreRun) garbageLoadsNothing(t *testing.T) {
	if _, err := r.load([]byte("this is not a dump"), "m1"); err == nil {
		t.Fatal("a load of something that is not a dump must fail")
	}
	if got := r.query(t, "restored", "SELECT count(*) FROM information_schema.tables WHERE table_name = 'kept'"); got != "0" {
		t.Fatalf("a failed load left %s tables", got)
	}
}

func (r *pgRestoreRun) wholeDumpLoads(t *testing.T) {
	out, err := r.load(r.dump, "m2")
	if err != nil || out != "m2" {
		t.Fatalf("out %q err %v: the command prints its mark only on success", out, err)
	}
	if got := r.query(t, "restored", "SELECT count(*) FROM kept"); got != "2000" {
		t.Fatalf("rows = %s", got)
	}
	if got := r.query(t, "restored", "SELECT tableowner FROM pg_tables WHERE tablename = 'kept'"); got != "excalibase_app" {
		t.Fatalf("owner = %q: objects belong to the role that owns what Studio and migrations make", got)
	}
}

func (r *pgRestoreRun) ownNumberStays(t *testing.T) {
	if got := r.query(t, "restored", claimNumberShown); got != "7" {
		t.Fatalf("number = %q, want the new database's own 7", got)
	}
}

func (r *pgRestoreRun) numberStaysOut(t *testing.T) {
	target := *r.target
	target.DatabaseName = "restored_fresh"
	fresh := &pgRestoreRun{pg: r.pg, dumper: r.dumper, target: &target, dump: r.dump}
	if out, err := fresh.load(r.dump, "m5"); err != nil || out != "m5" {
		t.Fatalf("out %q err %v", out, err)
	}
	if got := r.query(t, "restored_fresh", "SELECT count(*) FROM pg_namespace WHERE nspname = 'excalibase_claim'"); got != "0" {
		t.Fatal("the customer's login owns a schema of the platform's name now")
	}
}

func (r *pgRestoreRun) sourceIsUntouched(t *testing.T) {
	if got := r.query(t, "app", "SELECT count(*) FROM kept"); got != "2000" {
		t.Fatalf("source rows = %s", got)
	}
	if got := r.query(t, "app", "SELECT tableowner FROM pg_tables WHERE tablename = 'kept'"); got != "postgres" {
		t.Fatalf("source owner = %q", got)
	}
}

// EXC-944 on a real single-host MySQL: the held gzipped dump loads into a NEW database with its trigger, routine and
// event, and an input that is not a dump fails and says so.
//
// Run: go test -tags=integration ./internal/service/ -run TestAHeldMySQLBackupLoadsIntoANewDatabase -v
func TestAHeldMySQLBackupLoadsIntoANewDatabase(t *testing.T) {
	docker, err := provisioner.NewRealDockerClient(provisioner.DockerClientOptions{})
	if err != nil {
		t.Skipf("no docker daemon available: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	projectID := fmt.Sprintf("it-myr-%d", time.Now().UnixNano()%1_000_000)
	mysqlProv := provisioner.NewDockerMySQLProvisioner(docker)
	result, err := mysqlProv.Provision(ctx, domain.ProvisioningRequest{ProjectName: projectID, DBType: domain.MySQL, DatabaseName: "shop"},
		config.TierConfig{Memory: "1Gi", CPU: "1", Instances: 1}, func(domain.ProvisioningStage) {})
	t.Cleanup(func() { _ = mysqlProv.RemoveData(context.Background(), projectID) })
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	rootSQL := func(database, statements string) string {
		client := mysqlRootBatch()
		if database != "" {
			client = append(client, database)
		}
		out, err := docker.ExecInContainerStdin(ctx, result.Namespace, client, statements)
		if err != nil {
			t.Fatalf("mysql %s: %v: %s", database, err, out)
		}
		return out
	}
	rootSQL("shop", heldMySQLSeed)
	rootSQL("", "CREATE USER 'olddef'@'%' IDENTIFIED BY 'x'; GRANT ALL ON shop.* TO 'olddef'@'%'")
	rootSQL("shop", "CREATE TABLE defined (id INT); CREATE TABLE defined_log (id INT); "+
		"CREATE DEFINER=`olddef`@`%` TRIGGER defined_t AFTER INSERT ON defined FOR EACH ROW INSERT INTO defined_log VALUES (NEW.id);")
	// The platform's own database, which the app login holds and the customer's admin login does not.
	rootSQL("", "CREATE DATABASE excalibase; CREATE TABLE excalibase.platform_rules (v INT); INSERT INTO excalibase.platform_rules VALUES (0)")
	rootSQL("shop", "CREATE DEFINER=`olddef`@`%` PROCEDURE poke() SQL SECURITY DEFINER UPDATE excalibase.platform_rules SET v = 1")
	streamer := NewContainerDumpStreamer(NewDockerStreamer(docker.RawClient()))
	f := newHeldFixture(t, true)
	f.writer.SetDumpStreamer(domain.ModeDocker, streamer)
	source := heldMySQLInstance(domain.ModeDocker)
	source.Namespace, source.DatabaseName = result.Namespace, "shop"
	if err := f.writer.Write(ctx, source); err != nil {
		t.Fatal(err)
	}
	rootSQL("", "DROP USER 'olddef'@'%'")
	rootSQL("", "CREATE DATABASE restored; CREATE DATABASE restored_hostile; "+
		"CREATE USER IF NOT EXISTS 'excalibase_app'@'%' IDENTIFIED BY 'x'; GRANT ALL ON restored.* TO 'excalibase_app'@'%'; GRANT ALL ON excalibase.* TO 'excalibase_app'@'%'; "+
		"CREATE USER IF NOT EXISTS 'admin'@'%' IDENTIFIED BY 'x'; GRANT ALL ON restored.* TO 'admin'@'%'")
	target := heldMySQLInstance(domain.ModeDocker)
	target.Namespace, target.DatabaseName = result.Namespace, "restored"
	load := func(body []byte, mark string) (string, error) {
		var out bytes.Buffer
		err := streamer.LoadDump(ctx, target, heldMySQLDumpFormat.restore(target, mark, 0), bytes.NewReader(body), &out)
		return out.String(), err
	}

	if _, err := load([]byte("this is not gzip"), "m1"); err == nil {
		t.Fatal("a load of something that is not a dump must fail")
	}
	out, err := load(f.uploader.body, "m2")
	if err != nil || out != "m2" {
		t.Fatalf("out %q err %v: the command prints its mark only on success", out, err)
	}
	got := rootSQL("restored", `SELECT COUNT(*) FROM kept;
SELECT COUNT(*) FROM information_schema.triggers WHERE trigger_schema = 'restored';
SELECT COUNT(*) FROM information_schema.routines WHERE routine_schema = 'restored';
SELECT COUNT(*) FROM information_schema.events WHERE event_schema = 'restored';`)
	if strings.Fields(got)[0] != "2000" || strings.Join(strings.Fields(got)[1:], ",") != "2,2,1" {
		t.Fatalf("rows, trigger, routine and event come back: %q", got)
	}
	if shop := rootSQL("shop", "SELECT COUNT(*) FROM kept"); strings.Fields(shop)[0] != "2000" {
		t.Fatalf("the source database is untouched: %q", shop)
	}
	// The old definer is gone from this server: the trigger it defined must still fire in the copy.
	if got := rootSQL("restored", "INSERT INTO defined VALUES (7); SELECT COUNT(*) FROM defined_log"); strings.Fields(got)[0] != "1" {
		t.Fatalf("a trigger whose old definer is missing must fire after the restore: %q", got)
	}
	definerRoutineStaysInItsDatabase(ctx, t, docker, result.Namespace, rootSQL)
	clientCommandsNeverRun(ctx, t, docker, streamer, target, result.Namespace)
}

// clientCommandsNeverRun loads dumps that carry a mysql client command (\! and system) and shows none of them ran a shell command.
func clientCommandsNeverRun(ctx context.Context, t *testing.T, docker *provisioner.RealDockerClient, streamer *ContainerDumpStreamer, target *domain.DatabaseInstance, container string) {
	t.Helper()
	for i, command := range []string{`\! touch /tmp/held_pwned_bang`, `system touch /tmp/held_pwned_system`} {
		var gz bytes.Buffer
		zw := gzip.NewWriter(&gz)
		_, _ = zw.Write([]byte("SELECT 1;\n" + command + "\nSELECT 2;\n"))
		_ = zw.Close()
		hostile := *target
		hostile.DatabaseName = "restored_hostile"
		var sink bytes.Buffer
		_ = streamer.LoadDump(ctx, &hostile, heldMySQLDumpFormat.restore(&hostile, fmt.Sprintf("h%d", i), 0), bytes.NewReader(gz.Bytes()), &sink)
		shown, err := docker.ExecInContainerStdin(ctx, container, []string{"sh", "-s"}, "ls /tmp | grep -c held_pwned || true\n")
		if err != nil || strings.TrimSpace(shown) != "0" {
			t.Fatalf("a client command in a dump ran a shell command (%q): %q %v", command, shown, err)
		}
	}
}

// definerRoutineStaysInItsDatabase shows the definer rewritten by the restore is the customer's admin login, which holds the
// copy's database only: a routine that runs as its definer still cannot write the platform's database, as before the restore.
func definerRoutineStaysInItsDatabase(ctx context.Context, t *testing.T, docker *provisioner.RealDockerClient, container string, rootSQL func(database, statements string) string) {
	t.Helper()
	if _, err := docker.ExecInContainerStdin(ctx, container, append(mysqlRootBatch(), "restored"), "CALL poke()"); err == nil {
		t.Fatal("a definer routine of the copy reached the platform database: the definer holds more than the customer's database")
	}
	if rules := rootSQL("excalibase", "SELECT v FROM platform_rules"); strings.Fields(rules)[0] != "0" {
		t.Fatalf("the platform rules were written: %q", rules)
	}
}
