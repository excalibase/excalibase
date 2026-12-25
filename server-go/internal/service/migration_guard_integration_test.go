//go:build integration

package service

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const migGuardProject = "guard"

type guardEnv struct {
	svc     *MigrationService
	app     *sql.DB
	history *MigrationHistory
}

func newGuardEnv(t *testing.T) guardEnv {
	t.Helper()
	pg := startRolePostgres(t)
	pg.psql(t, "CREATE ROLE excalibase_app LOGIN PASSWORD 'app-pass'; GRANT CREATE ON DATABASE app TO excalibase_app; "+
		"GRANT CREATE, USAGE ON SCHEMA public TO excalibase_app;")
	dir := t.TempDir()
	store, err := storage.NewFileSystemStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Create(&domain.DatabaseInstance{ProjectID: migGuardProject, Namespace: "ns", Status: "ACTIVE", DBType: domain.PostgreSQL}); err != nil {
		t.Fatal(err)
	}
	vault := newFakeVault()
	vault.Put("projects/"+migGuardProject+"/credentials/excalibase_app", map[string]string{
		"host": pg.host, "port": pg.port, "username": "excalibase_app", "password": "app-pass", "database": "app",
	})
	history := testHistory(dir)
	svc := NewMigrationService(store, vault, history)
	svc.overrides = dsnOverrides{host: pg.host, port: pg.port, sslmode: "disable"}
	return guardEnv{svc: svc, app: pg.connect(t, "excalibase_app", "app-pass"), history: history}
}

func (e guardEnv) apply(t *testing.T, version, script string) (*domain.MigrationRecord, error) {
	t.Helper()
	return e.svc.ApplyMigration(context.Background(), migGuardProject, domain.MigrationRequest{Version: version, Name: "n" + version, SQL: script, AppliedBy: "user-7"})
}

func (e guardEnv) rowCount(t *testing.T, table string) int {
	t.Helper()
	var n int
	if err := e.app.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestApplyMigration_AppliesInOrderAndRecordsWhoAndChecksum(t *testing.T) {
	env := newGuardEnv(t)
	for _, step := range [][2]string{{"V1", "CREATE TABLE a (id int)"}, {"V2", "ALTER TABLE a ADD COLUMN n text"}} {
		rec, err := env.apply(t, step[0], step[1])
		if err != nil || rec.Status != "APPLIED" {
			t.Fatalf("%s: rec=%+v err=%v", step[0], rec, err)
		}
		if rec.AppliedBy != "user-7" || rec.Checksum != migrationChecksum(step[1]) || len(rec.Checksum) != 64 {
			t.Errorf("%s: record %+v", step[0], rec)
		}
	}
	records, err := env.history.List(context.Background(), migGuardProject)
	if err != nil || len(records) != 2 || records[0].Version != "V1" || records[1].Version != "V2" {
		t.Fatalf("history %+v err=%v", records, err)
	}
}

func TestApplyMigration_RefusesAVersionAlreadyApplied(t *testing.T) {
	env := newGuardEnv(t)
	if _, err := env.apply(t, "V1", "CREATE TABLE a (id int)"); err != nil {
		t.Fatal(err)
	}
	rec, err := env.apply(t, "V1", "CREATE TABLE a (id int)")
	if !errors.Is(err, ErrMigrationApplied) || rec != nil {
		t.Fatalf("rec=%+v err=%v, want ErrMigrationApplied", rec, err)
	}
	records, _ := env.history.List(context.Background(), migGuardProject)
	if len(records) != 1 {
		t.Errorf("a refused apply records nothing: %+v", records)
	}
}

func TestApplyMigration_RefusesAnEditedMigrationAndRunsNothing(t *testing.T) {
	t.Parallel()
	env := newGuardEnv(t)
	if _, err := env.apply(t, "V1", "CREATE TABLE a (id int)"); err != nil {
		t.Fatal(err)
	}
	_, err := env.apply(t, "V1", "CREATE TABLE a_edited (id int)")
	if !errors.Is(err, ErrMigrationDrift) {
		t.Fatalf("err = %v, want ErrMigrationDrift", err)
	}
	if _, qErr := env.app.Exec("SELECT 1 FROM a_edited"); qErr == nil {
		t.Error("the edited SQL ran")
	}
}

func TestApplyMigration_AFailureRollsBackWholeAndHoldsNoVersion(t *testing.T) {
	t.Parallel()
	env := newGuardEnv(t)
	rec, err := env.apply(t, "V1", "CREATE TABLE half (id int); INSERT INTO nowhere VALUES (1)")
	if err != nil || rec.Status != "FAILED" {
		t.Fatalf("rec=%+v err=%v", rec, err)
	}
	if _, qErr := env.app.Exec("SELECT 1 FROM half"); qErr == nil {
		t.Error("the first statement of a failed script stayed")
	}
	retry, err := env.apply(t, "V1", "CREATE TABLE half (id int)")
	if err != nil || retry.Status != "APPLIED" {
		t.Fatalf("a fixed V1 must apply after a failed one: rec=%+v err=%v", retry, err)
	}
	items, err := env.svc.PlanMigrations(context.Background(), migGuardProject, []domain.MigrationRequest{{Version: "V1", SQL: "CREATE TABLE half (id int)"}})
	if err != nil || len(items) != 1 || items[0].State != domain.MigrationApplied {
		t.Errorf("items = %+v err = %v", items, err)
	}
}

func TestApplyMigration_ConcurrentAppliesOfOneVersionRunOnce(t *testing.T) {
	env := newGuardEnv(t)
	env.svc.queueWait = 20 * time.Second
	if _, err := env.app.Exec("CREATE TABLE runs (n int)"); err != nil {
		t.Fatal(err)
	}
	script := "INSERT INTO runs VALUES (1); SELECT pg_sleep(1)"
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = env.apply(t, "V1", script)
		}()
	}
	wg.Wait()
	refused := 0
	for _, err := range errs {
		if errors.Is(err, ErrMigrationApplied) {
			refused++
		} else if err != nil {
			t.Fatalf("unexpected %v", err)
		}
	}
	if refused != 1 || env.rowCount(t, "runs") != 1 {
		t.Fatalf("refused=%d runs=%d: the migration must run once", refused, env.rowCount(t, "runs"))
	}
}

func TestApplyMigration_AMigrationQueuedTooLongIsRefusedAsBusy(t *testing.T) {
	env := newGuardEnv(t)
	env.svc.queueWait = 300 * time.Millisecond
	holder, err := env.app.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	if _, err := holder.ExecContext(context.Background(), "SELECT pg_advisory_lock($1)", migrationLockKey); err != nil {
		t.Fatal(err)
	}
	_, err = env.apply(t, "V2", "CREATE TABLE b (id int)")
	if !errors.Is(err, ErrMigrationBusy) {
		t.Fatalf("err = %v, want ErrMigrationBusy", err)
	}
	if _, err := holder.ExecContext(context.Background(), "SELECT pg_advisory_unlock($1)", migrationLockKey); err != nil {
		t.Fatal(err)
	}
}

type refusingInsertStore struct{ MigrationHistoryStore }

func (refusingInsertStore) Insert(context.Context, domain.MigrationRecord) (bool, error) {
	return false, errors.New("platform database is down")
}

// The RUNNING record is saved before the script runs, so a platform database that is down means nothing ran.
func TestApplyMigration_ARunningRecordThatCannotBeSavedRunsNothing(t *testing.T) {
	env := newGuardEnv(t)
	env.svc.history = NewMigrationHistory(refusingInsertStore{NewMemoryMigrationHistoryStore()}, t.TempDir())
	env.svc.recordBackoff = time.Millisecond
	rec, err := env.apply(t, "V1", "CREATE TABLE kept (id int)")
	if err == nil || errors.Is(err, ErrMigrationNotRecorded) || rec != nil {
		t.Fatalf("rec=%+v err=%v, want a plain error: nothing ran", rec, err)
	}
	if _, qErr := env.app.Exec("SELECT 1 FROM kept"); qErr == nil {
		t.Error("the script ran without a record to say so")
	}
}

type refusingSettleStore struct{ MigrationHistoryStore }

func (refusingSettleStore) Settle(context.Context, domain.MigrationRecord) (bool, error) {
	return false, errors.New("platform database is down")
}

func TestApplyMigration_AnAppliedMigrationThatCannotBeRecordedIsAnError(t *testing.T) {
	env := newGuardEnv(t)
	env.svc.history = NewMigrationHistory(refusingSettleStore{NewMemoryMigrationHistoryStore()}, t.TempDir())
	env.svc.recordBackoff = time.Millisecond
	env.svc.settleGiveUp = 50 * time.Millisecond
	env.svc.syncWait = 20 * time.Second
	script := "CREATE TABLE kept (id int)"
	rec, err := env.apply(t, "V1", script)
	if !errors.Is(err, ErrMigrationNotRecorded) || rec != nil {
		t.Fatalf("rec=%+v err=%v, want ErrMigrationNotRecorded", rec, err)
	}
	if !strings.Contains(err.Error(), migrationChecksum(script)) {
		t.Errorf("the error must name the checksum: %v", err)
	}
	if env.rowCount(t, "kept") != 0 {
		t.Error("the table is there, as the error says it applied")
	}
}

func TestApplyMigration_AScriptWithItsOwnCommitIsRefusedAndRunsNothing(t *testing.T) {
	env := newGuardEnv(t)
	_, err := env.apply(t, "V3", "CREATE TABLE a (id int); COMMIT; INSERT INTO nowhere VALUES (1)")
	if !errors.Is(err, ErrMigrationInvalid) {
		t.Fatalf("err = %v, want ErrMigrationInvalid", err)
	}
	if _, qErr := env.app.Exec("SELECT 1 FROM a"); qErr == nil {
		t.Error("a refused script ran")
	}
}

func TestApplyMigration_AVersionWithSpacesIsTheSameVersion(t *testing.T) {
	env := newGuardEnv(t)
	if _, err := env.apply(t, "V1", "CREATE TABLE a (id int)"); err != nil {
		t.Fatal(err)
	}
	if _, err := env.apply(t, "V1 ", "CREATE TABLE a (id int)"); !errors.Is(err, ErrMigrationApplied) {
		t.Fatalf("err = %v, want ErrMigrationApplied", err)
	}
	if _, err := env.apply(t, "   ", "SELECT 1"); !errors.Is(err, ErrMigrationInvalid) {
		t.Fatalf("a blank version: err = %v, want ErrMigrationInvalid", err)
	}
}
