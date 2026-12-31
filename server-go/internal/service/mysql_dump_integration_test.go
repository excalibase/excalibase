//go:build integration

package service

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// EXC-1404 on a real MySQL: an event with ";;" anywhere in it fails the regular backup and the last one at once, by
// name, and leaves nothing running; the same signs elsewhere are backed up.
//
// Run: go test -tags=integration ./internal/service/ -run TestABackupNamesTheEventMysqldumpCannotWrite -v
func TestABackupNamesTheEventMysqldumpCannotWrite(t *testing.T) {
	w := newEventWorld(t)
	w.sql(t, `CREATE TABLE kept (note VARCHAR(9) COMMENT ';;'); INSERT INTO kept VALUES (';;');
CREATE PROCEDURE says() SELECT ';;';
CREATE EVENT harmless ON SCHEDULE EVERY 1 DAY COMMENT 'a; ;' DO SELECT ';';
CREATE DATABASE other; CREATE EVENT other.semi ON SCHEDULE EVERY 1 DAY DO SELECT ';;';`)
	t.Run("the last backup does not look at another database", w.lastBackupSkipsAnotherDatabase)
	t.Run("the regular backup looks at every database", w.regularBackupLooksAtEveryDatabase)
	for where, create := range map[string]string{
		"text":    "CREATE EVENT semi ON SCHEDULE EVERY 1 DAY DO SELECT 'a;;b';",
		"comment": "CREATE EVENT semi ON SCHEDULE EVERY 1 DAY COMMENT 'a;;b' DO SELECT 1;",
		"name":    "CREATE EVENT `semi;;` ON SCHEDULE EVERY 1 DAY DO SELECT 1;",
		"definer": "CREATE DEFINER = `a;;b`@`%` EVENT semi ON SCHEDULE EVERY 1 DAY DISABLE DO SELECT 1;",
	} {
		t.Run("in its "+where, func(t *testing.T) { w.refusedByName(t, create) })
	}
}

// A name outside plain letters is read and asked for as it is written, by the refusal and by the last backup.
//
// Run: go test -tags=integration ./internal/service/ -run TestAMySQLBackupKeepsTheLettersOfAName -v
func TestAMySQLBackupKeepsTheLettersOfAName(t *testing.T) {
	w := newEventWorld(t)
	t.Run("an event with an umlaut is named as it is written", w.umlautEventIsNamedAsWritten)
	t.Run("the last backup takes a database with an umlaut", w.lastBackupTakesAnUmlautDatabase)
}

// eventWorld is one real MySQL project and the two backups that dump it.
type eventWorld struct {
	docker    provisioner.DockerClient
	container string
	streamer  *DockerStreamer
	regular   *HostMySQLBackupAdapter
	inst      *domain.DatabaseInstance
}

func newEventWorld(t *testing.T) *eventWorld {
	t.Helper()
	docker, err := provisioner.NewRealDockerClient(provisioner.DockerClientOptions{})
	if err != nil {
		t.Fatalf("no docker daemon available: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	t.Cleanup(cancel)
	projectID := fmt.Sprintf("it-myev-%d", time.Now().UnixNano()%1_000_000)
	mysqlProv := provisioner.NewDockerMySQLProvisioner(docker)
	result, err := mysqlProv.Provision(ctx, domain.ProvisioningRequest{ProjectName: projectID, DBType: domain.MySQL, DatabaseName: "shop"},
		config.TierConfig{Memory: "1Gi", CPU: "1", Instances: 1}, func(domain.ProvisioningStage) {})
	t.Cleanup(func() { _ = mysqlProv.RemoveData(context.Background(), projectID) })
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	streamer := NewDockerStreamer(docker.RawClient())
	inst := heldMySQLInstance(domain.ModeDocker)
	inst.ProjectID, inst.Namespace, inst.DatabaseName = projectID, result.Namespace, "shop"
	regular := NewHostMySQLBackupAdapter(HostMySQLBackupAdapterConfig{Docker: docker, MySQL: mysqlProv, Streamer: streamer,
		Uploader: newFakeS3Uploader(), Records: &fakeBackupRecordStore{}, Bucket: "it", KeyPrefix: "backups/", Instances: emptyInstanceStore(t)})
	return &eventWorld{docker: docker, container: result.Namespace, streamer: streamer, regular: regular, inst: inst}
}

func (w *eventWorld) sql(t *testing.T, statements string) string {
	t.Helper()
	out, err := w.docker.ExecInContainerStdin(t.Context(), w.container, append(mysqlRootBatch(), "shop"), statements)
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return out
}

// within runs a backup. A dump that never ends does not hear its context on a single host, so the test gives up by itself.
func (w *eventWorld) within(t *testing.T, run func() error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- run() }()
	select {
	case err := <-done:
		return err
	case <-time.After(20 * time.Second):
		t.Fatal("the backup never ends")
		return nil
	}
}

// sqlInUTF8 sends names with their own letters; without it the server reads them as latin1 and a fault in ours hides.
func (w *eventWorld) sqlInUTF8(t *testing.T, statements string) string {
	t.Helper()
	out, err := w.docker.ExecInContainerStdin(t.Context(), w.container, append(mysqlRootBatch(), "--default-character-set=utf8mb4"), statements)
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return out
}

func (w *eventWorld) umlautEventIsNamedAsWritten(t *testing.T) {
	w.sqlInUTF8(t, "CREATE EVENT shop.`täglich;;` ON SCHEDULE EVERY 1 DAY DO SELECT 1;")
	defer w.sqlInUTF8(t, "DROP EVENT shop.`täglich;;`;")
	if err := w.backup(t); err == nil || !strings.Contains(err.Error(), "of: shop.täglich;;.") {
		t.Errorf("the regular backup names it as written: %v", err)
	}
	w.last(t).failedWithNoObject(t, "of: shop.täglich;;.")
}

func (w *eventWorld) lastBackupTakesAnUmlautDatabase(t *testing.T) {
	w.sqlInUTF8(t, "CREATE DATABASE `ödd`; USE `ödd`; CREATE TABLE kept (note VARCHAR(9)); INSERT INTO kept VALUES ('über');\n"+
		"CREATE EVENT `nächtlich` ON SCHEDULE EVERY 1 DAY DO SELECT 1;")
	f := w.lastOf(t, "ödd")
	if record := f.records.only(t); record.status != "COMPLETED" {
		t.Fatalf("%+v", record)
	}
	w.sqlInUTF8(t, "CREATE DATABASE again;\nUSE again;\n"+gunzipHeld(t, f.uploader.body))
	got := w.sqlInUTF8(t, "SELECT note FROM again.kept; SELECT event_name FROM information_schema.events WHERE event_schema = 'again';")
	if strings.Join(strings.Fields(got), " ") != "über nächtlich" {
		t.Errorf("row and event come back: %q", got)
	}
}

func (w *eventWorld) last(t *testing.T) *heldFixture {
	t.Helper()
	return w.lastOf(t, "shop")
}

// lastOf takes the last backup of database.
func (w *eventWorld) lastOf(t *testing.T, database string) *heldFixture {
	t.Helper()
	f := newHeldFixture(t, true)
	f.writer.SetDumpStreamer(domain.ModeDocker, NewContainerDumpStreamer(w.streamer))
	held := heldMySQLInstance(domain.ModeDocker)
	held.Namespace, held.DatabaseName = w.container, database
	if err := w.within(t, func() error { return f.writer.Write(t.Context(), held) }); err != nil {
		t.Fatal(err)
	}
	return f
}

func (w *eventWorld) backup(t *testing.T) error {
	t.Helper()
	return w.within(t, func() error { _, err := w.regular.TriggerManual(t.Context(), w.inst); return err })
}

func (w *eventWorld) lastBackupSkipsAnotherDatabase(t *testing.T) {
	f := w.last(t)
	if record := f.records.only(t); record.status != "COMPLETED" {
		t.Fatalf("%+v", record)
	}
	w.sql(t, "CREATE DATABASE again;\nUSE again;\n"+gunzipHeld(t, f.uploader.body))
	if got := strings.Fields(w.sql(t, "SELECT note FROM again.kept; CALL again.says(); SELECT event_comment FROM information_schema.events WHERE event_schema = 'again';")); strings.Join(got, " ") != ";; ;; a; ;" {
		t.Fatalf("row, procedure and event come back: %q", got)
	}
	w.sql(t, "DROP DATABASE again;")
}

func (w *eventWorld) regularBackupLooksAtEveryDatabase(t *testing.T) {
	if err := w.backup(t); err == nil || !strings.Contains(err.Error(), "other.semi") {
		t.Fatalf("want the event named: %v", err)
	}
	w.sql(t, "DROP DATABASE other;")
	if err := w.backup(t); err != nil {
		t.Fatalf("the same signs in a row, a comment and a procedure are backed up: %v", err)
	}
}

func (w *eventWorld) refusedByName(t *testing.T, create string) {
	w.sql(t, create)
	defer w.sql(t, "DROP EVENT IF EXISTS semi; DROP EVENT IF EXISTS `semi;;`;")
	began := time.Now()
	if err := w.backup(t); err == nil || !strings.Contains(err.Error(), "Two semicolons in a row") || !strings.Contains(err.Error(), "shop.semi") {
		t.Errorf("the regular backup names it: %v", err)
	}
	w.last(t).failedWithNoObject(t, "shop.semi")
	if took := time.Since(began); took > 15*time.Second {
		t.Errorf("both answer at once, took %s", took)
	}
	left, err := w.docker.ExecInContainerStdin(t.Context(), w.container, []string{"bash", "-c", "grep -laz '^mysqldump' /proc/[0-9]*/cmdline | wc -l"}, "")
	if err != nil || strings.TrimSpace(left) != "0" {
		t.Errorf("no mysqldump is left running: %q %v", left, err)
	}
}
