package service

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// realRestore is the real restorer on the REAL provisioning service, wired as cmd/server/retained_backups.go does.
// Only the cluster, the object store and the command beside the database are doubles: a request the service refuses
// must be red here, which a double of the service can never show.
type realRestore struct {
	svc      *ProvisioningService
	restorer *HeldBackupRestorer
	backups  restoreBackups
	object   *restoreStore
	loader   *restoreLoader
	audit    *auditRows
	org      string
	builds   []func()
}

func newRealRestore(t *testing.T, recordType, body string) *realRestore {
	t.Helper()
	svc, _, mock, container := containerService(t)
	mock.AutoReconcileClusters = true
	mock.WildcardExecOutput = "1\n"
	mysql := provisioner.NewMySQLProvisioner(mock)
	poll := provisioner.NewPoller(time.Millisecond, 100*time.Millisecond)
	mysql.SetPollers(poll, poll)
	svc.factory = provisioner.NewFactory(provisioner.NewPostgreSQLProvisioner(mock, ""), mysql)
	r := &realRestore{svc: svc, object: &restoreStore{body: body}, loader: &restoreLoader{}, audit: &auditRows{}, org: "org1"}
	svc.SetBackgroundRunner(func(build func()) { r.builds = append(r.builds, build) })
	now := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	record := storage.RetainedServiceBackup{ID: restoreBackupID, ContainerID: container, OrgID: r.org, ContainerName: "shop",
		Kind: HeldBackupKindDatabase, ServiceID: "olddb", Type: recordType, Status: serviceBackupCompleted, SizeBytes: int64(len(body)),
		Location: "s3://platform-backups/database/" + container + "/olddb/hb-1.dump", RetainedUntil: now.Add(144 * time.Hour)}
	r.backups = restoreBackups{byID: map[string]storage.RetainedServiceBackup{record.ID: record}}
	r.restorer = NewHeldBackupRestorer(HeldBackupRestorerDeps{Backups: r.backups, Containers: svc.containers, Databases: svc, Instances: svc.store,
		Storage: StaticBackupStorage(&domain.S3Credentials{Bucket: "platform-backups"}), Audit: r.audit, Now: func() time.Time { return now },
		Open: func(context.Context, *domain.S3Credentials) (HeldObjectStore, error) { return r.object, nil }, LinkOrigin: heldTestOrigin})
	r.restorer.SetLoader(domain.ModeK8s, r.loader)
	return r
}

func (r *realRestore) start(name string) (*HeldRestoreStarted, error) {
	return r.restorer.Restore(context.Background(), HeldRestoreRequest{OrgID: r.org, BackupID: restoreBackupID, ActorID: testUser1, DatabaseName: name})
}

// finish runs the builds the service put in the background.
func (r *realRestore) finish() {
	builds := r.builds
	r.builds = nil
	for _, build := range builds {
		build()
	}
}

func (r *realRestore) row(t *testing.T, id string) *domain.DatabaseInstance {
	t.Helper()
	row, err := r.svc.store.FindByProjectID(id)
	if err != nil {
		t.Fatal(err)
	}
	return row
}

// pgDumpHead is the head of a pg_dump custom-format file, as pg_dump of that major writes it, for a server of version.
func pgDumpHead(archiveMinor byte, version string) string {
	head := []byte{'P', 'G', 'D', 'M', 'P', 1, archiveMinor, 0, 4, 8, 1}
	number := func(n int) { head = binary.LittleEndian.AppendUint32(append(head, 0), uint32(n)) }
	text := func(s string) { number(len(s)); head = append(head, s...) }
	if archiveMinor >= 15 {
		head = append(head, 1)
	} else {
		head = append(head, 1, 1, 0, 0, 0) // -1: the default level
	}
	for _, part := range []int{9, 41, 14, 2, 0, 127, 0} {
		number(part)
	}
	text("app")
	text(version)
	text(version)
	return string(head) + "the rest of the archive"
}

func TestAKeptBackupComesBackThroughTheRealService(t *testing.T) {
	for _, c := range []struct {
		name, recordType, body string
		engine                 domain.DatabaseType
	}{
		{"postgres", HeldBackupTypePgDump, pgDumpHead(16, "17.12 (Debian 17.12-1.pgdg13+1)"), domain.PostgreSQL},
		{"mysql", HeldBackupTypeMySQLDump, "gzip bytes", domain.MySQL},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRealRestore(t, c.recordType, c.body)
			started, err := r.start("back")
			if err != nil {
				t.Fatalf("the restore never starts; the customer reads: %v", err)
			}
			r.finish()
			row := r.row(t, started.DatabaseID)
			if row == nil || row.Status != string(domain.StatusActive) || row.DBType != c.engine {
				t.Fatalf("row %+v, want an ACTIVE %s", row, c.engine)
			}
			if r.loader.stdin != c.body || r.loader.inst.ProjectID != started.DatabaseID {
				t.Fatalf("loaded %q", r.loader.stdin)
			}
		})
	}
}

// What the head of the file says decides the version of the new database, before anything is made.
func TestTheNewDatabaseRunsThePostgresTheBackupNames(t *testing.T) {
	for name, c := range map[string]struct{ body, want string }{
		"14":            {pgDumpHead(14, "14.25 (Debian 14.25-1.pgdg13+1)"), "14"},
		"15":            {pgDumpHead(14, "15.20"), "15"},
		"not said":      {"some other file", "17"},
		"an empty file": {"", "17"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRealRestore(t, HeldBackupTypePgDump, c.body)
			started, err := r.start("back")
			if err != nil {
				t.Fatal(err)
			}
			if row := r.row(t, started.DatabaseID); row.PostgresVersion != c.want {
				t.Errorf("Postgres %s, want %s", row.PostgresVersion, c.want)
			}
		})
	}
}

func TestARestoreIsRefusedBeforeAnythingIsMade(t *testing.T) {
	newer := newRealRestore(t, HeldBackupTypePgDump, pgDumpHead(16, "18.1"))
	closed := newRealRestore(t, HeldBackupTypePgDump, pgDumpHead(16, "17.12"))
	closed.restorer.open = func(context.Context, *domain.S3Credentials) (HeldObjectStore, error) {
		return nil, errors.New("dial 10.0.0.1")
	}
	for want, r := range map[error]*realRestore{ErrHeldBackupNewer: newer, ErrHeldBackupUnreadable: closed} {
		_, err := r.start("back")
		if !errors.Is(err, want) || strings.Contains(err.Error(), "10.0.0.1") {
			t.Errorf("answer %v, want %v", err, want)
		}
		if rows, _ := r.svc.store.FindAll(); len(rows) != 0 || len(r.builds) != 0 {
			t.Errorf("%v: %d rows, %d builds", want, len(rows), len(r.builds))
		}
	}
}

// A store that takes the connection and never answers is told soon, and nothing is made.
func TestASilentStoreDoesNotHoldTheRestoreClick(t *testing.T) {
	silent, err := net.Listen("tcp", "127.0.0.1:0") // it accepts by itself, nobody answers
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	r := newRealRestore(t, HeldBackupTypePgDump, pgDumpHead(16, "17.12"))
	r.restorer.headLimit = 200 * time.Millisecond
	r.restorer.open = func(ctx context.Context, _ *domain.S3Credentials) (HeldObjectStore, error) {
		return NewAWSS3Uploader(ctx, AWSS3UploaderConfig{AccessKeyID: "a", SecretAccessKey: "b",
			Endpoint: "http://" + silent.Addr().String(), UsePathStyle: true, silence: 10 * time.Second})
	}
	begun := time.Now()
	_, err = r.start("back")
	if !errors.Is(err, ErrHeldBackupUnreadable) || time.Since(begun) > 5*time.Second {
		t.Errorf("answered %v after %s", err, time.Since(begun))
	}
	if rows, _ := r.svc.store.FindAll(); len(rows) != 0 || len(r.builds) != 0 {
		t.Errorf("%d rows, %d builds", len(rows), len(r.builds))
	}
}

// stuckLoader is a load that never ends by itself.
type stuckLoader struct{}

func (stuckLoader) LoadDump(ctx context.Context, _ *domain.DatabaseInstance, _ []string, _ io.Reader, _ io.Writer) error {
	<-ctx.Done()
	return ctx.Err()
}

// endedContextClaims refuses a lease to a context that has ended, as the platform database does.
type endedContextClaims struct{ ProjectOperationClaimer }

func (c endedContextClaims) Claim(ctx context.Context, projectID string, op ProjectOperation) (func(), bool, error) {
	if ctx.Err() != nil {
		return nil, false, ctx.Err()
	}
	return c.ProjectOperationClaimer.Claim(ctx, projectID, op)
}

func TestALoadThatRunsOutOfTimeIsStillClearedAway(t *testing.T) {
	r := newRealRestore(t, HeldBackupTypePgDump, pgDumpHead(16, "17.12"))
	r.svc.SetOperationClaimer(endedContextClaims{r.svc.claimer()})
	r.restorer.SetLoader(domain.ModeK8s, stuckLoader{})
	r.restorer.loadLimit = 20 * time.Millisecond
	started, err := r.start("back")
	if err != nil {
		t.Fatal(err)
	}
	r.finish()
	if row := r.row(t, started.DatabaseID); row != nil {
		t.Fatalf("the database of the load that ran out of time is still there: %s", row.Status)
	}
}
