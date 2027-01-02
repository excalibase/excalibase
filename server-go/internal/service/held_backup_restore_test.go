package service

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/storagesvc"
)

const (
	restoreOrg       = "org-1"
	restoreContainer = "prj-aaaaaaaaaaaa"
	restoreBackupID  = "hb-1"
	restoreObject    = "PGDMP-bytes"
	restoreNewDB     = "newdbid"
)

type restoreBackups struct {
	byID map[string]storage.RetainedServiceBackup
}

func (f restoreBackups) GetRetainedServiceBackup(_ context.Context, orgID, id string) (*storage.RetainedServiceBackup, error) {
	if b, ok := f.byID[id]; ok && b.OrgID == orgID {
		return &b, nil
	}
	return nil, storage.ErrRetainedBackupNotFound
}

type restoreContainers struct{ project *domain.Project }

func (f restoreContainers) FindProject(context.Context, string) (*domain.Project, error) {
	if f.project == nil {
		return nil, storage.ErrContainerNotFound
	}
	return f.project, nil
}

// restoreDatabases stands in for the provisioning service: it admits (or refuses) and lets a test finish the build.
type restoreDatabases struct {
	admitErr   error
	asked      []domain.ProvisioningRequest
	container  string
	actor      string
	built      HeldDatabaseBuilt
	settled    []string
	settleErr  error
	removed    []string
	removedWhy string
	removeErr  error
	// leaseHeld is true between a load's lease being handed out and given back; removedWhileHeld records a removal made inside it.
	leaseHeld        bool
	removedWhileHeld bool
	settledWhileHeld bool
}

func (f *restoreDatabases) hand() func() {
	f.leaseHeld = true
	return func() { f.leaseHeld = false }
}

func (f *restoreDatabases) AddRestoringDatabase(_ context.Context, containerID, ownerID string, req domain.ProvisioningRequest, built HeldDatabaseBuilt) (*domain.ProvisioningResponse, error) {
	if f.admitErr != nil {
		return nil, f.admitErr
	}
	f.asked, f.container, f.actor, f.built = append(f.asked, req), containerID, ownerID, built
	return &domain.ProvisioningResponse{ProjectID: restoreNewDB, ProjectName: req.ProjectName, Status: "PROVISIONING"}, nil
}

func (f *restoreDatabases) SettleRestoredDatabase(id string) error {
	f.settled, f.settledWhileHeld = append(f.settled, id), f.leaseHeld
	return f.settleErr
}

func (f *restoreDatabases) RemoveFailedRestoredDatabase(_ context.Context, _, id, reason string) error {
	f.removed, f.removedWhy, f.removedWhileHeld = append(f.removed, id), reason, f.leaseHeld
	return f.removeErr
}

type restoreInstances struct{ inst *domain.DatabaseInstance }

func (f restoreInstances) FindByProjectID(string) (*domain.DatabaseInstance, error) {
	return f.inst, nil
}

// restoreStore is the backup bucket: one object, or none, and what was signed.
type restoreStore struct {
	// mu guards what is recorded: two restores use one store at once.
	mu      sync.Mutex
	body    string
	missing bool
	// breaksAfter > 0 makes the stream fail after that many bytes.
	breaksAfter int
	openedKeys  []string
	// reads lists every Head and Get the download path made, ranges the Range each Get carried.
	reads   []string
	ranges  []string
	headErr error
}

func (s *restoreStore) Download(_ context.Context, bucket, key string) (io.ReadCloser, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.openedKeys = append(s.openedKeys, bucket+"/"+key)
	if s.missing {
		return nil, errors.New("NoSuchKey")
	}
	if s.breaksAfter > 0 {
		return io.NopCloser(io.MultiReader(strings.NewReader(s.body[:s.breaksAfter]), brokenReader{})), nil
	}
	return io.NopCloser(strings.NewReader(s.body)), nil
}

func (s *restoreStore) Head(_ context.Context, bucket, key string) (*storagesvc.StreamedObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads = append(s.reads, "head "+bucket+"/"+key)
	if s.headErr != nil {
		return nil, s.headErr
	}
	return &storagesvc.StreamedObject{ContentLength: int64(len(s.body)), ETag: "etag-1", LastModified: time.Unix(1_700_000_000, 0)}, nil
}

func (s *restoreStore) Get(_ context.Context, bucket, key, rangeHeader string) (*storagesvc.StreamedObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads = append(s.reads, "get "+bucket+"/"+key)
	s.ranges = append(s.ranges, rangeHeader)
	return &storagesvc.StreamedObject{Body: io.NopCloser(strings.NewReader(s.body)), ContentLength: int64(len(s.body)), ETag: "etag-1"}, nil
}

// restoreLoader plays the database: it reads the whole object from stdin and answers with the mark it was given.
type restoreLoader struct {
	cmd    []string
	inst   *domain.DatabaseInstance
	stdin  string
	answer string // "" echoes the mark
	err    error
	calls  int
}

func (l *restoreLoader) LoadDump(_ context.Context, inst *domain.DatabaseInstance, cmd []string, src io.Reader, out io.Writer) error {
	l.calls++
	l.cmd, l.inst = cmd, inst
	body, _ := io.ReadAll(src)
	l.stdin = string(body)
	if l.err != nil {
		return l.err
	}
	answer := l.answer
	if answer == "" {
		answer = markOfRestore(cmd)
	}
	_, err := io.WriteString(out, answer)
	return err
}

func markOfRestore(cmd []string) string {
	_, after, _ := strings.Cut(cmd[2], "mark=")
	mark, _, _ := strings.Cut(after, ";")
	return mark
}

type auditRows struct {
	mu   sync.Mutex // two background loads log at once
	rows []domain.AuditEntry
}

func (a *auditRows) LogAudit(_ context.Context, e *domain.AuditEntry) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.rows = append(a.rows, *e)
	return nil
}

func (a *auditRows) actions() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []string
	for _, r := range a.rows {
		out = append(out, r.Action)
	}
	return out
}

type restoreFixture struct {
	restorer  *HeldBackupRestorer
	backups   restoreBackups
	databases *restoreDatabases
	store     *restoreStore
	loader    *restoreLoader
	audit     *auditRows
	now       time.Time
}

func heldBackupRecord() storage.RetainedServiceBackup {
	return storage.RetainedServiceBackup{ID: restoreBackupID, ContainerID: restoreContainer, OrgID: restoreOrg, ContainerName: "shop",
		Kind: HeldBackupKindDatabase, ServiceID: "olddb", Type: HeldBackupTypePgDump, Status: "COMPLETED", SizeBytes: 11,
		Location:      "s3://platform-backups/database/" + restoreContainer + "/olddb/hb-1.dump",
		RetainedUntil: time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)}
}

func newRestoreFixture(t *testing.T, record storage.RetainedServiceBackup) *restoreFixture {
	t.Helper()
	f := &restoreFixture{now: time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC), databases: &restoreDatabases{},
		store: &restoreStore{body: restoreObject}, loader: &restoreLoader{}, audit: &auditRows{},
		backups: restoreBackups{byID: map[string]storage.RetainedServiceBackup{record.ID: record}}}
	newInst := heldTestInstance(domain.ModeK8s)
	newInst.ProjectID, newInst.OrgID, newInst.DatabaseName = restoreNewDB, restoreOrg, "newdb"
	f.restorer = NewHeldBackupRestorer(HeldBackupRestorerDeps{
		Backups: f.backups, Containers: restoreContainers{&domain.Project{ID: restoreContainer, OrgID: restoreOrg, Status: domain.ProjectActive}},
		Databases: f.databases, Instances: restoreInstances{newInst}, Storage: StaticBackupStorage(&domain.S3Credentials{Bucket: "platform-backups", SecretAccessKey: "store-secret"}),
		Open:  func(context.Context, *domain.S3Credentials) (HeldObjectStore, error) { return f.store, nil },
		Audit: f.audit, Now: func() time.Time { return f.now }, LinkOrigin: heldTestOrigin})
	f.restorer.SetLoader(domain.ModeK8s, f.loader)
	return f
}

func (f *restoreFixture) restore(t *testing.T) (*HeldRestoreStarted, error) {
	t.Helper()
	return f.restorer.Restore(context.Background(), HeldRestoreRequest{OrgID: restoreOrg, BackupID: restoreBackupID, ActorID: "u1", DatabaseName: "restored"})
}

func TestARestoreLoadsTheHeldBackupIntoANewDatabaseAndActivatesIt(t *testing.T) {
	f := newRestoreFixture(t, heldBackupRecord())
	started, err := f.restore(t)
	if err != nil {
		t.Fatal(err)
	}
	if started.DatabaseID != restoreNewDB || started.DatabaseID == "olddb" || f.databases.container != restoreContainer || f.databases.actor != "u1" {
		t.Fatalf("started %+v into %s by %s: a restore is always a NEW database of the same project", started, f.databases.container, f.databases.actor)
	}
	if req := f.databases.asked[0]; req.DBType != domain.PostgreSQL || req.ProjectName != "restored" {
		t.Fatalf("the new database asks for %+v", req)
	}
	if f.loader.calls != 0 || len(f.databases.settled) != 0 {
		t.Fatal("nothing loads before the new database is built")
	}
	f.databases.built(context.Background(), restoreNewDB, true, func() {})
	assertLoadedIntoTheNewDatabase(t, f)
	assertAuditNamesWhoWhatAndWhere(t, f, "held_backup.restore.start,held_backup.restore.finish")
}

func assertLoadedIntoTheNewDatabase(t *testing.T, f *restoreFixture) {
	t.Helper()
	if f.loader.stdin != restoreObject || f.loader.inst.ProjectID != restoreNewDB || !strings.Contains(f.loader.cmd[2], "pg_restore") {
		t.Fatalf("loaded %q into %s with %q", f.loader.stdin, f.loader.inst.ProjectID, f.loader.cmd)
	}
	if got := f.store.openedKeys; len(got) != 1 || got[0] != "platform-backups/database/"+restoreContainer+"/olddb/hb-1.dump" {
		t.Fatalf("read %v", got)
	}
	if len(f.databases.settled) != 1 || f.databases.settled[0] != restoreNewDB || len(f.databases.removed) != 0 {
		t.Fatalf("settled %v removed %v", f.databases.settled, f.databases.removed)
	}
}

func assertAuditNamesWhoWhatAndWhere(t *testing.T, f *restoreFixture, wantActions string) {
	t.Helper()
	if got := strings.Join(f.audit.actions(), ","); got != wantActions {
		t.Fatalf("audit: %s, want %s", got, wantActions)
	}
	for _, row := range f.audit.rows {
		if row.UserID != "u1" || row.ResourceID != restoreBackupID || !strings.Contains(row.Details, restoreNewDB) {
			t.Errorf("audit row %+v names who, what and the new database", row)
		}
	}
}

func TestAMySQLHeldBackupAddsAMySQLDatabase(t *testing.T) {
	record := heldBackupRecord()
	record.Type = HeldBackupTypeMySQLDump
	f := newRestoreFixture(t, record)
	if _, err := f.restore(t); err != nil {
		t.Fatal(err)
	}
	if got := f.databases.asked[0].DBType; got != domain.MySQL {
		t.Fatalf("engine %v", got)
	}
	f.restorer.SetLoader(domain.ModeK8s, f.loader)
	f.databases.built(context.Background(), restoreNewDB, true, func() {})
	if !strings.Contains(f.loader.cmd[2], "| mysql --binary-mode") {
		t.Fatalf("cmd %q", f.loader.cmd)
	}
}

func TestAHeldBackupThatIsNotRestorableIsRefusedBeforeAnythingIsCreated(t *testing.T) {
	type change func(*storage.RetainedServiceBackup)
	refused := map[string]change{
		"a kind of backup it does not know yet (app volume)": func(b *storage.RetainedServiceBackup) { b.Kind, b.Type = "app-volume", "volume_tar" },
		"a known format under an unknown kind":               func(b *storage.RetainedServiceBackup) { b.Kind = "app-volume" },
		"a DocumentDB whole-server copy":                     func(b *storage.RetainedServiceBackup) { b.Type = HeldBackupTypeBaseBackup },
		"a type it does not know":                            func(b *storage.RetainedServiceBackup) { b.Type = "full" },
	}
	for name, mutate := range refused {
		t.Run(name, func(t *testing.T) {
			record := heldBackupRecord()
			mutate(&record)
			f := newRestoreFixture(t, record)
			_, err := f.restore(t)
			if !errors.Is(err, ErrHeldRestoreNotRestorable) || !strings.Contains(err.Error(), "not restorable yet") {
				t.Fatalf("got %v", err)
			}
			if len(f.databases.asked) != 0 || len(f.audit.rows) != 0 {
				t.Fatal("a refused restore creates nothing and starts no audit trail")
			}
		})
	}
	control := newRestoreFixture(t, heldBackupRecord())
	if _, err := control.restore(t); err != nil {
		t.Fatalf("the same record as a pg_dump restores: %v", err)
	}
}

func TestAHeldBackupThatIsNotWholeOrIsAboutToExpireIsRefused(t *testing.T) {
	cases := map[string]func(*restoreFixture, *storage.RetainedServiceBackup){
		"still running": func(_ *restoreFixture, b *storage.RetainedServiceBackup) { b.Status = "RUNNING" },
		"failed":        func(_ *restoreFixture, b *storage.RetainedServiceBackup) { b.Status = "FAILED" },
		"expires in 10m": func(f *restoreFixture, b *storage.RetainedServiceBackup) {
			b.RetainedUntil = f.now.Add(10 * time.Minute)
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			f := newRestoreFixture(t, heldBackupRecord())
			record := heldBackupRecord()
			mutate(f, &record)
			f.backups.byID[record.ID] = record
			if _, err := f.restore(t); err == nil || len(f.databases.asked) != 0 {
				t.Fatalf("got %v, asked %d", err, len(f.databases.asked))
			}
		})
	}
	ok := newRestoreFixture(t, heldBackupRecord())
	ok.backups.byID[restoreBackupID] = func() storage.RetainedServiceBackup {
		b := heldBackupRecord()
		b.RetainedUntil = ok.now.Add(3 * time.Hour)
		return b
	}()
	if _, err := ok.restore(t); err != nil {
		t.Fatalf("a backup with hours left restores: %v", err)
	}
}

func TestARestoreNeedsTheProjectItCameFromToStillBeThere(t *testing.T) {
	cases := map[string]*domain.Project{
		"deleted":          nil,
		"closing":          {ID: restoreContainer, OrgID: restoreOrg, Status: domain.ProjectDeleting},
		"another orgs":     {ID: restoreContainer, OrgID: "org-2", Status: domain.ProjectActive},
		"another projects": {ID: "prj-bbbbbbbbbbbb", OrgID: restoreOrg, Status: domain.ProjectActive},
	}
	for name, project := range cases {
		t.Run(name, func(t *testing.T) {
			f := newRestoreFixture(t, heldBackupRecord())
			f.restorer.containers = restoreContainers{project}
			if _, err := f.restore(t); !errors.Is(err, ErrHeldRestoreProjectGone) || len(f.databases.asked) != 0 {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestARestoreIsRefusedWhereAnAddOfADatabaseIsRefused(t *testing.T) {
	f := newRestoreFixture(t, heldBackupRecord())
	f.databases.admitErr = errors.New("org suspended")
	_, err := f.restore(t)
	if err == nil || !strings.Contains(err.Error(), "org suspended") {
		t.Fatalf("the admission's own refusal reaches the caller: %v", err)
	}
	if f.loader.calls != 0 || strings.Contains(strings.Join(f.audit.actions(), ","), "finish") {
		t.Fatal("a refused restore loads nothing")
	}
}

func TestARestoreWhoseLoadFailsRemovesOnlyTheDatabaseItCreated(t *testing.T) {
	failures := map[string]func(*restoreFixture){
		"the command fails":            func(f *restoreFixture) { f.loader.err = errors.New("exited 1: pg_restore: error") },
		"the stream ends without mark": func(f *restoreFixture) { f.loader.answer = "not-the-mark" },
		"the object cannot be read":    func(f *restoreFixture) { f.store.missing = true },
		// The command is told it succeeded (the mark is printed) but the stream into it was cut: that is never a whole backup.
		"the stream fails after every byte":     func(f *restoreFixture) { f.store.breaksAfter = len(restoreObject) },
		"the stream is shorter than the backup": func(f *restoreFixture) { f.store.body = "PGDMP" },
		"the object store cannot open": func(f *restoreFixture) {
			opened := 0
			f.restorer.open = func(context.Context, *domain.S3Credentials) (HeldObjectStore, error) {
				if opened++; opened > 1 { // it opened for the head, before the database was made
					return nil, errors.New("down")
				}
				return f.store, nil
			}
		},
		"no loader for the mode": func(f *restoreFixture) {
			f.restorer.loaders = map[domain.DeploymentMode]DumpLoader{domain.ModeDocker: f.loader}
		},
		"the database row is not found": func(f *restoreFixture) { f.restorer.instances = restoreInstances{} },
	}
	for name, breakIt := range failures {
		t.Run(name, func(t *testing.T) {
			f := newRestoreFixture(t, heldBackupRecord())
			breakIt(f)
			if _, err := f.restore(t); err != nil {
				t.Fatal(err)
			}
			f.databases.built(context.Background(), restoreNewDB, true, func() {})
			assertOnlyTheNewDatabaseWasRemoved(t, f)
		})
	}
}

func assertOnlyTheNewDatabaseWasRemoved(t *testing.T, f *restoreFixture) {
	t.Helper()
	if len(f.databases.settled) != 0 {
		t.Fatal("a failed load never activates the database")
	}
	if len(f.databases.removed) != 1 || f.databases.removed[0] != restoreNewDB {
		t.Fatalf("removed %v: exactly the database this restore created goes", f.databases.removed)
	}
	if strings.Contains(f.databases.removedWhy, "pg_restore") || strings.Contains(f.databases.removedWhy, "NoSuchKey") {
		t.Errorf("the reason shown to the customer carries internals: %q", f.databases.removedWhy)
	}
	if got := strings.Join(f.audit.actions(), ","); got != "held_backup.restore.start,held_backup.restore.fail" {
		t.Fatalf("audit: %s", got)
	}
}

// The lease of a load is what tells a recovery pass the load is alive: it covers the activation, and it is given back
// before the removal of a failed load, which claims the database itself.
func TestTheLoadsLeaseCoversTheActivationAndIsGivenBackBeforeARemoval(t *testing.T) {
	ok := newRestoreFixture(t, heldBackupRecord())
	if _, err := ok.restore(t); err != nil {
		t.Fatal(err)
	}
	ok.databases.built(context.Background(), restoreNewDB, true, ok.databases.hand())
	if !ok.databases.settledWhileHeld || ok.databases.leaseHeld {
		t.Fatalf("activation under the lease: %v, lease given back at the end: %v", ok.databases.settledWhileHeld, !ok.databases.leaseHeld)
	}

	failed := newRestoreFixture(t, heldBackupRecord())
	failed.restorer.instances = restoreInstances{}
	if _, err := failed.restore(t); err != nil {
		t.Fatal(err)
	}
	failed.databases.built(context.Background(), restoreNewDB, true, failed.databases.hand())
	if len(failed.databases.removed) != 1 || failed.databases.removedWhileHeld || failed.databases.leaseHeld {
		t.Fatalf("a removal must not run while the load holds the lease it would claim: %+v", failed.databases)
	}
}

func TestARestoreWhoseBuildFailedLoadsAndRemovesNothing(t *testing.T) {
	f := newRestoreFixture(t, heldBackupRecord())
	if _, err := f.restore(t); err != nil {
		t.Fatal(err)
	}
	f.databases.built(context.Background(), restoreNewDB, false, func() {})
	if f.loader.calls != 0 || len(f.databases.removed) != 0 || len(f.databases.settled) != 0 {
		t.Fatal("the failed build is already cleared away by its own path; nothing else is touched")
	}
	if got := strings.Join(f.audit.actions(), ","); got != "held_backup.restore.start,held_backup.restore.fail" {
		t.Fatalf("audit: %s", got)
	}
}

func TestADatabaseDeletedWhileItLoadsIsLeftToItsDeletion(t *testing.T) {
	f := newRestoreFixture(t, heldBackupRecord())
	f.databases.settleErr = storage.ErrProjectNotRestoring
	if _, err := f.restore(t); err != nil {
		t.Fatal(err)
	}
	f.databases.built(context.Background(), restoreNewDB, true, func() {})
	if len(f.databases.removed) != 0 {
		t.Fatal("a database a delete already claimed is the delete's, not the restore's")
	}
}

func TestARestoreNeverReadsAnObjectOutsideTheBackupsOwnPrefixOrBucket(t *testing.T) {
	for name, location := range map[string]string{
		"another bucket":      "s3://other-bucket/database/" + restoreContainer + "/olddb/hb-1.dump",
		"another containers":  "s3://platform-backups/database/prj-bbbbbbbbbbbb/olddb/hb-1.dump",
		"a traversal":         "s3://platform-backups/database/" + restoreContainer + "/../x/hb-1.dump",
		"not an object store": "files://projects/olddb/",
	} {
		t.Run(name, func(t *testing.T) {
			record := heldBackupRecord()
			record.Location = location
			f := newRestoreFixture(t, record)
			if _, err := f.restore(t); err == nil || len(f.databases.asked) != 0 {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestADownloadWorksForAKindRestoreDoesNotKnowAndIsRefusedForFilesOrForeignObjects(t *testing.T) {
	unknown := heldBackupRecord()
	unknown.Kind, unknown.Type = "app-volume", "volume_tar"
	unknown.Location = "s3://platform-backups/app-volume/" + restoreContainer + "/vol/hb-1.tar.gz"
	f := newRestoreFixture(t, unknown)
	if _, err := f.restorer.DownloadLink(context.Background(), HeldDownloadRequest{OrgID: restoreOrg, BackupID: restoreBackupID}); err != nil {
		t.Fatalf("an unknown kind still downloads: %v", err)
	}
	files := heldBackupRecord()
	files.Kind, files.Type, files.Location = HeldBackupKindFiles, HeldBackupTypeFiles, "files://projects/olddb/"
	g := newRestoreFixture(t, files)
	if _, err := g.restorer.DownloadLink(context.Background(), HeldDownloadRequest{OrgID: restoreOrg, BackupID: restoreBackupID}); !errors.Is(err, ErrHeldNotDownloadable) {
		t.Fatalf("files are not one object: %v", err)
	}
	foreign := heldBackupRecord()
	foreign.Location = "s3://platform-backups/database/prj-bbbbbbbbbbbb/olddb/hb-1.dump"
	h := newRestoreFixture(t, foreign)
	if _, err := h.restorer.DownloadLink(context.Background(), HeldDownloadRequest{OrgID: restoreOrg, BackupID: restoreBackupID}); err == nil {
		t.Fatalf("a location outside the backup's prefix gets no link: %v", err)
	}
	bad := heldBackupRecord()
	bad.Status = "FAILED"
	k := newRestoreFixture(t, bad)
	if _, err := k.restorer.DownloadLink(context.Background(), HeldDownloadRequest{OrgID: restoreOrg, BackupID: restoreBackupID}); !errors.Is(err, ErrHeldBackupNotCompleted) {
		t.Fatalf("a failed backup has no object to download: %v", err)
	}
}

func TestAnotherOrgsBackupIsNotFoundForRestoreAndDownload(t *testing.T) {
	f := newRestoreFixture(t, heldBackupRecord())
	if _, err := f.restorer.Restore(context.Background(), HeldRestoreRequest{OrgID: "org-2", BackupID: restoreBackupID}); !errors.Is(err, storage.ErrRetainedBackupNotFound) {
		t.Fatalf("restore: %v", err)
	}
	if _, err := f.restorer.DownloadLink(context.Background(), HeldDownloadRequest{OrgID: "org-2", BackupID: restoreBackupID}); !errors.Is(err, storage.ErrRetainedBackupNotFound) {
		t.Fatalf("download: %v", err)
	}
}

func TestWhatIsRestorableAndDownloadableIsStatedPerBackup(t *testing.T) {
	cases := []struct {
		name          string
		change        func(*storage.RetainedServiceBackup)
		restore, down bool
	}{
		{"pg_dump", func(*storage.RetainedServiceBackup) {}, true, true},
		{"mysqldump", func(b *storage.RetainedServiceBackup) { b.Type = HeldBackupTypeMySQLDump }, true, true},
		{"documentdb copy", func(b *storage.RetainedServiceBackup) { b.Type = HeldBackupTypeBaseBackup }, false, true},
		{"unknown kind", func(b *storage.RetainedServiceBackup) { b.Kind, b.Type = "app-volume", "x" }, false, true},
		{"failed", func(b *storage.RetainedServiceBackup) { b.Status = "FAILED" }, false, false},
	}
	for _, c := range cases {
		b := heldBackupRecord()
		c.change(&b)
		got := HeldSupportOf(b)
		if got.Restorable != c.restore || got.Downloadable != c.down {
			t.Errorf("%s: %+v", c.name, got)
		}
	}
}

func TestAVolumeWithoutRoomIsToldPlainlyAndAnyOtherFailureIsNot(t *testing.T) {
	for cause, want := range map[string]string{
		"exited 1: " + heldNoSpaceText: HeldRestoreNoSpaceReason,
		"exited 1: pg_restore: error":  HeldRestoreFailedReason,
	} {
		f := newRestoreFixture(t, heldBackupRecord())
		f.loader.err = errors.New(cause)
		if _, err := f.restore(t); err != nil {
			t.Fatal(err)
		}
		f.databases.built(context.Background(), restoreNewDB, true, func() {})
		if f.databases.removedWhy != want {
			t.Errorf("cause %q told %q, want %q", cause, f.databases.removedWhy, want)
		}
	}
}
