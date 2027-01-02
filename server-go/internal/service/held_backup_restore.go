package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/metrics"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/storagesvc"
)

// A held backup is restored into a NEW database of the project it came from (EXC-944): the new database is added the
// way any database is, so the org's suspension, its credit and its plan limits apply to it exactly as to a database
// someone creates, and a restore that would be stopped again at once is refused at the door. It is built RESTORING,
// loaded from the stored object, and only then made ACTIVE. A load that fails removes that new database and nothing
// else: nothing the restore did not create is ever written, overwritten or deleted.
const (
	heldRestoreTimeout = 2 * time.Hour
	// HeldRestoreMinRemaining is how long a backup must still be held for a restore to start: the purge deletes the
	// object when the hold ends, and a load that is cut off by it would only fail.
	HeldRestoreMinRemaining = time.Hour

	auditResourceHeldBackup = "held_backup"
	auditHeldRestoreStart   = "held_backup.restore.start"
	auditHeldRestoreFinish  = "held_backup.restore.finish"
	auditHeldRestoreFail    = "held_backup.restore.fail"
	auditKeyProject         = "projectId"
	openStoreFormat         = "open the backup store: %w"

	// HeldRestoreNoSpaceReason is the failure a customer can act on: the data does not fit the new database's disk.
	HeldRestoreNoSpaceReason = "the data of this backup does not fit the disk a new database gets on your plan, so the new database was removed; the backup is still kept. Download it and load it yourself into a database with a larger disk"
	// HeldRestoreFailedReason is all the customer is told of any other failed load; the cause is in the log.
	HeldRestoreFailedReason = "the backup could not be loaded into the new database, so the new database was removed; the backup is still kept. Restore it again, or download it"
)

var (
	// ErrHeldRestoreNotRestorable is a held backup of a kind or format restore does not read yet. Its download still works.
	ErrHeldRestoreNotRestorable = errors.New("this held backup is not restorable yet; download it instead")
	// ErrHeldBackupNotCompleted is a held backup with no finished object.
	ErrHeldBackupNotCompleted = errors.New("this held backup did not finish, so there is nothing to restore or download")
	// ErrHeldBackupExpiring is a held backup whose hold ends too soon for a restore to finish.
	ErrHeldBackupExpiring = errors.New("this held backup expires too soon to restore; download it instead")
	// ErrHeldRestoreProjectGone is a backup whose project is deleted, in another org or closing: there is nowhere to restore it.
	ErrHeldRestoreProjectGone = errors.New("the project this backup came from no longer exists, so it cannot be restored; download it instead")
	// ErrHeldRestoreNotConfigured is a server with no way to load a backup into a database.
	ErrHeldRestoreNotConfigured = errors.New("restoring a held backup is not available on this server")
)

// DumpLoader runs a command beside a database with src on its stdin and its stdout in out.
type DumpLoader interface {
	LoadDump(ctx context.Context, inst *domain.DatabaseInstance, cmd []string, src io.Reader, out io.Writer) error
}

// HeldObjectStore is the platform backup store as a held backup reads it. Nothing on it mints a link: a customer's
// download is streamed through the platform's own address (EXC-1136).
type HeldObjectStore interface {
	Download(ctx context.Context, bucket, key string) (io.ReadCloser, error)
	// Head says what the object is, with no body.
	Head(ctx context.Context, bucket, key string) (*storagesvc.StreamedObject, error)
	// Get opens the object; rangeHeader is the reader's Range value or "".
	Get(ctx context.Context, bucket, key, rangeHeader string) (*storagesvc.StreamedObject, error)
}

// HeldObjectStoreFactory opens the platform backup store.
type HeldObjectStoreFactory func(ctx context.Context, creds *domain.S3Credentials) (HeldObjectStore, error)

type heldRestoreDatabases interface {
	AddRestoringDatabase(ctx context.Context, containerID, ownerID string, req domain.ProvisioningRequest, built HeldDatabaseBuilt) (*domain.ProvisioningResponse, error)
	SettleRestoredDatabase(databaseID string) error
	RemoveFailedRestoredDatabase(ctx context.Context, containerID, databaseID, reason string) error
}

// heldBackupSource reads one held backup of an org; another org's is not found.
type heldBackupSource interface {
	GetRetainedServiceBackup(ctx context.Context, orgID, id string) (*storage.RetainedServiceBackup, error)
}

type heldRestoreInstances interface {
	FindByProjectID(projectID string) (*domain.DatabaseInstance, error)
}

type heldAuditSink interface {
	LogAudit(ctx context.Context, entry *domain.AuditEntry) error
}

// HeldBackupRestorerDeps is what a restorer is built from.
type HeldBackupRestorerDeps struct {
	Backups    heldBackupSource
	Containers storage.ContainerFinder
	Databases  heldRestoreDatabases
	Instances  heldRestoreInstances
	Storage    BackupStorageSource
	Open       HeldObjectStoreFactory
	Audit      heldAuditSink
	Now        func() time.Time
	// LinkOrigin is the platform's own address, which download links name.
	LinkOrigin string
}

// HeldBackupRestorer restores and offers the download of an org's held backups.
type HeldBackupRestorer struct {
	backups    heldBackupSource
	containers storage.ContainerFinder
	databases  heldRestoreDatabases
	instances  heldRestoreInstances
	storage    BackupStorageSource
	open       HeldObjectStoreFactory
	audit      heldAuditSink
	now        func() time.Time
	linkOrigin string
	loaders    map[domain.DeploymentMode]DumpLoader
	// loadLimit bounds one load, headLimit the look into the file before it.
	loadLimit, headLimit time.Duration
}

func NewHeldBackupRestorer(d HeldBackupRestorerDeps) *HeldBackupRestorer {
	now := d.Now
	if now == nil {
		now = time.Now
	}
	return &HeldBackupRestorer{backups: d.Backups, containers: d.Containers, databases: d.Databases, instances: d.Instances,
		storage: d.Storage, open: d.Open, audit: d.Audit, now: now, linkOrigin: d.LinkOrigin, loaders: map[domain.DeploymentMode]DumpLoader{}, loadLimit: heldRestoreTimeout, headLimit: heldHeadTimeout}
}

// SetLoader is how a database of the mode is reached; a mode with none restores nothing.
func (r *HeldBackupRestorer) SetLoader(mode domain.DeploymentMode, loader DumpLoader) {
	r.loaders[mode] = loader
}

// HeldRestoreRequest asks for one held backup of an org to be restored by the actor.
type HeldRestoreRequest struct {
	OrgID, BackupID, ActorID, ClientIP string
	// DatabaseName names the new database; it is needed when the project already holds another.
	DatabaseName string
}

// HeldRestoreStarted is the new database a restore is loading.
type HeldRestoreStarted struct {
	DatabaseID   string `json:"databaseId"`
	DatabaseName string `json:"databaseName,omitempty"`
	ProjectID    string `json:"projectId"`
	Status       string `json:"status"`
}

// Restore admits the new database and starts loading the backup into it in the background.
func (r *HeldBackupRestorer) Restore(ctx context.Context, req HeldRestoreRequest) (*HeldRestoreStarted, error) {
	backup, err := r.backups.GetRetainedServiceBackup(ctx, req.OrgID, req.BackupID)
	if err != nil {
		return nil, err
	}
	format, err := r.checkRestorable(ctx, req, backup)
	if err != nil {
		return nil, err
	}
	major, err := r.postgresMajorFor(ctx, *backup, format)
	if err != nil {
		return nil, err
	}
	accepted, err := r.databases.AddRestoringDatabase(ctx, backup.ContainerID, req.ActorID,
		domain.ProvisioningRequest{DBType: heldEngineOf(format), PostgresVersion: major, ProjectName: req.DatabaseName}, r.afterBuild(req, *backup, format))
	if err != nil {
		return nil, err
	}
	r.record(ctx, req.ActorID, req.ClientIP, auditHeldRestoreStart, backup.ID, map[string]any{auditKeyProject: backup.ContainerID, "databaseId": accepted.ProjectID})
	return &HeldRestoreStarted{DatabaseID: accepted.ProjectID, DatabaseName: accepted.ProjectName, ProjectID: backup.ContainerID, Status: accepted.Status}, nil
}

// heldRestoreRefusals are checkRestorable's answers of "no", apart from a check it could not make.
var heldRestoreRefusals = []error{ErrHeldRestoreNotRestorable, ErrHeldBackupNotCompleted, ErrHeldBackupExpiring,
	ErrHeldRestoreNotConfigured, ErrHeldRestoreProjectGone, ErrBackupStorageNotConfigured, ErrBackupLocationUnsafe}

// CanRestore says whether Restore would take this backup now, so that nothing offers a restore it refuses.
func (r *HeldBackupRestorer) CanRestore(ctx context.Context, orgID string, backup storage.RetainedServiceBackup) (bool, error) {
	_, err := r.checkRestorable(ctx, HeldRestoreRequest{OrgID: orgID}, &backup)
	for _, refusal := range heldRestoreRefusals {
		if errors.Is(err, refusal) {
			return false, nil
		}
	}
	return err == nil, err
}

// checkRestorable refuses everything that makes a restore pointless before the new database is created.
func (r *HeldBackupRestorer) checkRestorable(ctx context.Context, req HeldRestoreRequest, backup *storage.RetainedServiceBackup) (heldFormat, error) {
	format, ok := heldRestoreFormatOf(*backup)
	if !ok {
		return heldFormat{}, ErrHeldRestoreNotRestorable
	}
	if backup.Status != serviceBackupCompleted {
		return heldFormat{}, ErrHeldBackupNotCompleted
	}
	if backup.RetainedUntil.Sub(r.now()) < HeldRestoreMinRemaining {
		return heldFormat{}, ErrHeldBackupExpiring
	}
	if len(r.loaders) == 0 || r.open == nil {
		return heldFormat{}, ErrHeldRestoreNotConfigured
	}
	if _, _, err := r.objectOf(*backup); err != nil {
		return heldFormat{}, err
	}
	container, err := r.containers.FindProject(ctx, backup.ContainerID)
	if errors.Is(err, storage.ErrContainerNotFound) || (err == nil && (container == nil || container.ID != backup.ContainerID ||
		container.OrgID != req.OrgID || container.Status != domain.ProjectActive)) {
		return heldFormat{}, ErrHeldRestoreProjectGone
	}
	if err != nil {
		return heldFormat{}, fmt.Errorf("read the project of held backup %s: %w", backup.ID, err)
	}
	return format, nil
}

// objectOf is the one object of the platform backup bucket the record names, under its own kind and container.
func (r *HeldBackupRestorer) objectOf(backup storage.RetainedServiceBackup) (bucket, key string, err error) {
	creds, ok := r.storage.BackupStorage()
	if !ok || creds == nil {
		return "", "", ErrBackupStorageNotConfigured
	}
	bucket, key, err = splitBackupLocation(backup.Location)
	if err != nil {
		return "", "", err
	}
	if bucket != creds.Bucket || !ownKey(backup, key) {
		return "", "", fmt.Errorf("%w: %q is not under this backup's own prefix", ErrBackupLocationUnsafe, backup.Location)
	}
	return bucket, key, nil
}

// afterBuild loads the backup once the new database is built, then activates it; any failure removes it.
func (r *HeldBackupRestorer) afterBuild(req HeldRestoreRequest, backup storage.RetainedServiceBackup, format heldFormat) HeldDatabaseBuilt {
	return func(ctx context.Context, databaseID string, ok bool, release func()) {
		release = sync.OnceFunc(release)
		defer release()
		details := map[string]any{auditKeyProject: backup.ContainerID, "databaseId": databaseID}
		if !ok {
			r.record(ctx, req.ActorID, req.ClientIP, auditHeldRestoreFail, backup.ID, details)
			return
		}
		ctx, cancel := context.WithTimeout(ctx, r.loadLimit)
		defer cancel()
		if err := r.load(ctx, backup, format, databaseID); err != nil {
			log.Printf("held backup %s restore into %s failed: %v", backup.ID, databaseID, err)
			release()
			r.fail(ctx, req, backup, databaseID, details, failureReasonOf(err))
			return
		}
		err := r.databases.SettleRestoredDatabase(databaseID)
		if errors.Is(err, storage.ErrProjectNotRestoring) {
			log.Printf("held backup %s restore into %s stopped: the database is no longer being restored", backup.ID, databaseID)
			r.record(ctx, req.ActorID, req.ClientIP, auditHeldRestoreFail, backup.ID, details)
			return
		}
		if err != nil {
			log.Printf("held backup %s restore into %s could not activate it: %v", backup.ID, databaseID, err)
			release()
			r.fail(ctx, req, backup, databaseID, details, HeldRestoreFailedReason)
			return
		}
		r.record(ctx, req.ActorID, req.ClientIP, auditHeldRestoreFinish, backup.ID, details)
	}
}

// failureReasonOf is what the customer is told of a failed load: the cause is in the log, except for a volume without room,
// which they can act on.
func failureReasonOf(err error) string {
	if strings.Contains(err.Error(), heldNoSpaceText) {
		return HeldRestoreNoSpaceReason
	}
	return HeldRestoreFailedReason
}

func (r *HeldBackupRestorer) fail(ctx context.Context, req HeldRestoreRequest, backup storage.RetainedServiceBackup, databaseID string, details map[string]any, reason string) {
	// The load may have used up its time; its database is removed on a time of its own.
	ctx, cancel := provisioner.CleanupContext(ctx)
	defer cancel()
	if err := r.databases.RemoveFailedRestoredDatabase(ctx, backup.ContainerID, databaseID, reason); err != nil {
		log.Printf("ERROR: remove the database %s of a failed held backup restore: %v", databaseID, err)
		details["removeFailed"] = true
	}
	// One still filed as being loaded is removed, and counted, by the recovery pass.
	if row, err := r.instances.FindByProjectID(databaseID); err != nil || !filedAsLoading(row) {
		countFailedOperation(metrics.OperationRestore, databaseID, nil)
	}
	r.record(ctx, req.ActorID, req.ClientIP, auditHeldRestoreFail, backup.ID, details)
}

// filedAsLoading is a database a held restore created and is still loading, which the recovery pass looks for.
func filedAsLoading(inst *domain.DatabaseInstance) bool {
	return inst != nil && inst.Status == string(domain.StatusRestoring) && inst.CurrentStep == domain.RestoreStepLoadingHeldBackup
}

// load streams the object into the restore command of the new database and demands the command's completion mark.
func (r *HeldBackupRestorer) load(ctx context.Context, backup storage.RetainedServiceBackup, format heldFormat, databaseID string) error {
	inst, err := r.instances.FindByProjectID(databaseID)
	if err != nil || inst == nil {
		return fmt.Errorf("read the new database %s: %v", databaseID, err)
	}
	loader, ok := r.loaders[modeOf(inst)]
	if !ok {
		return fmt.Errorf("%w: no loader for %s", ErrHeldRestoreNotConfigured, modeOf(inst))
	}
	bucket, key, err := r.objectOf(backup)
	if err != nil {
		return err
	}
	creds, _ := r.storage.BackupStorage()
	store, err := r.open(ctx, creds)
	if err != nil {
		return fmt.Errorf(openStoreFormat, err)
	}
	object, err := store.Download(ctx, bucket, key)
	if err != nil {
		return fmt.Errorf("read the held backup object: %w", err)
	}
	defer object.Close()
	mark, err := newHeldMark()
	if err != nil {
		return err
	}
	sink := &heldMarkSink{}
	source := &heldObjectReader{src: object}
	if err := loader.LoadDump(ctx, inst, format.restore(inst, mark, backup.SizeBytes), source, sink); err != nil {
		return fmt.Errorf(whatFailedFormat, format.tool+" restore", err)
	}
	if err := source.complete(backup.SizeBytes); err != nil {
		return err
	}
	if sink.text() != mark {
		return errHeldBackupIncomplete
	}
	return nil
}

// heldObjectReader hands the object to the restore command and remembers what the stream did. A stream cut short on the
// way in (the exec client of a pod swallows a read error on its stdin) must never look like a whole backup: a read error,
// or fewer bytes than the backup's recorded size, fails the load whatever the command printed.
type heldObjectReader struct {
	src io.Reader
	n   int64
	err error
}

func (r *heldObjectReader) Read(p []byte) (int, error) {
	n, err := r.src.Read(p)
	r.n += int64(n)
	if err != nil && !errors.Is(err, io.EOF) {
		r.err = err
	}
	return n, err
}

// complete says whether the whole object went in.
func (r *heldObjectReader) complete(size int64) error {
	if r.err != nil {
		return fmt.Errorf("read the held backup object: %w", r.err)
	}
	// A record with no size (an old one) skips the count; pg_restore and gzip catch a truncated archive on their own.
	if size > 0 && r.n != size {
		return fmt.Errorf("%w: read %d of %d bytes", errHeldBackupIncomplete, r.n, size)
	}
	return nil
}

// heldMarkSink keeps the first bytes of a command's stdout: a restore prints nothing but its mark.
type heldMarkSink struct{ buf bytes.Buffer }

const heldMarkSinkLimit = 256

func (s *heldMarkSink) Write(p []byte) (int, error) {
	if room := heldMarkSinkLimit - s.buf.Len(); room > 0 {
		s.buf.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

func (s *heldMarkSink) text() string { return s.buf.String() }

func (r *HeldBackupRestorer) record(ctx context.Context, actorID, clientIP, action, backupID string, details map[string]any) {
	if r.audit == nil {
		return
	}
	encoded, _ := json.Marshal(details)
	now := r.now()
	entry := &domain.AuditEntry{UserID: actorID, Action: action, Resource: auditResourceHeldBackup, ResourceID: backupID,
		Details: string(encoded), IPAddress: clientIP, Timestamp: &now}
	if err := r.audit.LogAudit(ctx, entry); err != nil {
		log.Printf("ERROR: audit %s of held backup %s: %v", action, backupID, err)
	}
}

// heldRestoreFormatOf is the format a held backup record can be restored from.
func heldRestoreFormatOf(backup storage.RetainedServiceBackup) (heldFormat, bool) {
	if backup.Kind != HeldBackupKindDatabase {
		return heldFormat{}, false
	}
	for _, format := range []heldFormat{heldPgDumpFormat, heldMySQLDumpFormat} {
		if format.recordType == backup.Type && format.restore != nil {
			return format, true
		}
	}
	return heldFormat{}, false
}

// heldEngineOf is the engine of the database a format restores into.
func heldEngineOf(format heldFormat) domain.DatabaseType {
	if format.recordType == HeldBackupTypeMySQLDump {
		return domain.MySQL
	}
	return domain.PostgreSQL
}
