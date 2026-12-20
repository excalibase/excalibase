package service

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// A held backup of a Postgres database (EXC-944) is one pg_dump custom-format object at
// <kind>/<container id>/<database id>/<backup id>.dump in the platform backup bucket: the layout the
// service backup purge removes, and a format pg_restore loads into any new database of the same or a newer major.
// A MySQL database's is a gzipped mysqldump (held_backup_formats.go).
const (
	HeldBackupKindDatabase  = "database"
	HeldBackupTypePgDump    = "pg_dump"
	HeldBackupTypeMySQLDump = "mysqldump"
	heldBackupExtension     = ".dump"
	// DefaultHeldBackupMaxBytes bounds one dump; a bigger one fails and the database's own backups are what is kept.
	DefaultHeldBackupMaxBytes int64 = 20 << 30
	heldBackupTimeout               = 2 * time.Hour
	// HeldBackupWakeTimeout bounds waking a sleeping serverless database before its backup, Postgres ready included.
	HeldBackupWakeTimeout = 10 * time.Minute
	heldMarkBytes         = 32
	// heldDumpBody prints the mark only after pg_dump exits 0. The mark and the dump arguments are set before it
	// (heldShellCommand), each as one quoted word.
	heldDumpBody = `pg_dump "$@" && printf '%s' "$mark"`
)

var (
	// errHeldBackupTooBig is a dump that grew past the size cap.
	errHeldBackupTooBig = errors.New("the dump is over the held backup size cap")
	// errHeldBackupIncomplete is a stream that ended without the mark: pg_dump failed or the stream was cut short.
	errHeldBackupIncomplete = errors.New("the dump stream is incomplete: it ended without its completion mark")
)

// DumpStreamer runs a command beside a database and streams its stdout into dst.
type DumpStreamer interface {
	StreamDump(ctx context.Context, inst *domain.DatabaseInstance, cmd []string, dst io.Writer) error
}

// ObjectUploader stores one object.
type ObjectUploader interface {
	Upload(ctx context.Context, bucket, key string, body io.Reader) (int64, error)
}

// ObjectUploaderFactory opens an uploader on the platform backup store.
type ObjectUploaderFactory func(ctx context.Context, creds *domain.S3Credentials) (ObjectUploader, error)

// SleepingDatabaseWaker wakes the Postgres cluster of a serverless database that is asleep, and returns once it
// serves. An awake cluster, and one that is not asleep in the pool, is left as it is.
type SleepingDatabaseWaker interface {
	WakeCluster(ctx context.Context, namespace, cluster string) error
}

// StoppedDatabaseStarter starts a database that is stopped, and returns once it serves. A database that runs is left
// as it is. PauseService implements it.
type StoppedDatabaseStarter interface {
	StartForBackup(ctx context.Context, inst *domain.DatabaseInstance) error
}

// databaseHomes finds the container that holds a database.
type databaseHomes interface {
	ProjectForDatabase(ctx context.Context, databaseID string) (*domain.Project, error)
}

// HeldBackupWriter takes the held backup of a database while its removal tears it down.
type HeldBackupWriter struct {
	records   storage.HeldServiceBackupWriter
	homes     databaseHomes
	storage   BackupStorageSource
	open      ObjectUploaderFactory
	flags     features.Flags
	streamers map[domain.DeploymentMode]DumpStreamer
	maxBytes  int64
	waker     SleepingDatabaseWaker
	starter   StoppedDatabaseStarter
	wakeAfter time.Duration
	// namespaces confirms a project's namespace is gone before its last copy; nil never does.
	namespaces k8s.NamespaceProber
}

func NewHeldBackupWriter(records storage.HeldServiceBackupWriter, homes databaseHomes, backups BackupStorageSource, open ObjectUploaderFactory, flags features.Flags) *HeldBackupWriter {
	return &HeldBackupWriter{records: records, homes: homes, storage: backups, open: open, flags: flags,
		streamers: map[domain.DeploymentMode]DumpStreamer{}, maxBytes: DefaultHeldBackupMaxBytes, wakeAfter: HeldBackupWakeTimeout}
}

// SetDumpStreamer is how a database of the mode is reached; a mode with none takes no held backup.
func (w *HeldBackupWriter) SetDumpStreamer(mode domain.DeploymentMode, streamer DumpStreamer) {
	w.streamers[mode] = streamer
}

// SetWaker is how a serverless database asleep is woken before its dump (a Kubernetes cluster with the warm pool).
// Without one, a sleeping database fails its dump, and the failure is recorded.
func (w *HeldBackupWriter) SetWaker(waker SleepingDatabaseWaker) { w.waker = waker }

// SetStarter is how a database stopped by its project's deletion is started before its dump: a scheduled deletion
// stops the database at once and removes it when the grace ends. Without one, a stopped database fails its dump,
// and the failure is recorded.
func (w *HeldBackupWriter) SetStarter(starter StoppedDatabaseStarter) { w.starter = starter }

// SetWakeTimeout replaces the bound of one wake.
func (w *HeldBackupWriter) SetWakeTimeout(limit time.Duration) { w.wakeAfter = limit }

// SetMaxBytes replaces the size cap of one dump.
func (w *HeldBackupWriter) SetMaxBytes(limit int64) { w.maxBytes = limit }

// heldTarget is a database a held backup can be taken of, with where it goes.
type heldTarget struct {
	streamer DumpStreamer
	creds    *domain.S3Credentials
	format   heldFormat
}

// Write takes the held backup. A dump or upload that fails is recorded FAILED and the removal goes on, since
// the database is going either way; only a record that cannot be read or written stops the step, because an
// object with no record would never be purged.
func (w *HeldBackupWriter) Write(ctx context.Context, inst *domain.DatabaseInstance) error {
	target, ok := w.targetOf(ctx, inst)
	if !ok {
		return nil
	}
	container, err := w.homes.ProjectForDatabase(ctx, inst.ProjectID)
	if errors.Is(err, storage.ErrContainerNotFound) || (err == nil && container == nil) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("find the container of %s: %w", inst.ProjectID, err)
	}
	completed, err := w.records.SettleHeldServiceBackups(ctx, HeldBackupKindDatabase, inst.ProjectID)
	if err != nil || completed {
		return err
	}
	start, err := w.begin(ctx, container.ID, inst.ProjectID, target)
	if errors.Is(err, storage.ErrHeldBackupServiceGone) {
		return nil
	}
	if err != nil {
		return err
	}
	return w.dumpAndRecord(ctx, inst, target, start)
}

// targetOf says whether a held backup is taken of the database, and how.
func (w *HeldBackupWriter) targetOf(ctx context.Context, inst *domain.DatabaseInstance) (heldTarget, bool) {

	format, ok := heldFormatOf(inst)
	if !ok {
		return heldTarget{}, false
	}
	streamer, ok := w.streamers[modeOf(inst)]
	if !ok {
		return heldTarget{}, false
	}
	creds, ok := w.storage.BackupStorage()
	if !ok || creds == nil || creds.Bucket == "" {
		log.Printf("held backup of %s skipped: no platform backup store", inst.ProjectID)
		return heldTarget{}, false
	}
	return heldTarget{streamer: streamer, creds: creds, format: format}, true
}

func (w *HeldBackupWriter) begin(ctx context.Context, containerID, databaseID string, target heldTarget) (storage.HeldServiceBackupStart, error) {
	id, err := newHeldBackupID()
	if err != nil {
		return storage.HeldServiceBackupStart{}, err
	}
	key := HeldBackupKindDatabase + "/" + containerID + "/" + databaseID + "/" + id + target.format.extension
	start := storage.HeldServiceBackupStart{ID: id, ContainerID: containerID, ServiceID: databaseID, Kind: HeldBackupKindDatabase,
		Type: target.format.recordType, Location: "s3://" + target.creds.Bucket + "/" + key}
	return start, w.records.BeginHeldServiceBackup(ctx, start)
}

// dumpAndRecord streams the dump into the object and ends the record either way.
func (w *HeldBackupWriter) dumpAndRecord(ctx context.Context, inst *domain.DatabaseInstance, target heldTarget, start storage.HeldServiceBackupStart) error {
	if namespaceGoneFor(ctx, w.namespaces, inst) {
		log.Printf("held backup %s of %s not taken: its namespace %s is gone", start.ID, inst.ProjectID, inst.Namespace)
		return w.records.FailHeldServiceBackup(ctx, start.ID, heldFinalPrefix+errHeldDatabaseNamespaceGone.Error())
	}
	size, err := w.upload(ctx, inst, target, start)
	if err == nil {
		return w.records.FinishHeldServiceBackup(ctx, start.ID, size)
	}
	log.Printf("held backup %s of %s failed: %v", start.ID, inst.ProjectID, err)
	return w.records.FailHeldServiceBackup(ctx, start.ID, err.Error())
}

func (w *HeldBackupWriter) upload(ctx context.Context, inst *domain.DatabaseInstance, target heldTarget, start storage.HeldServiceBackupStart) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, heldBackupTimeout)
	defer cancel()
	if err := w.wakeForDump(ctx, inst); err != nil {
		return 0, err
	}
	if err := w.startForDump(ctx, inst); err != nil {
		return 0, err
	}
	uploader, err := w.open(ctx, target.creds)
	if err != nil {
		return 0, fmt.Errorf("open the backup store for a held backup: %w", err)
	}
	mark, err := newHeldMark()
	if err != nil {
		return 0, err
	}
	key := start.Location[len("s3://"+target.creds.Bucket+"/"):]
	reader, writer := io.Pipe()
	sink := &heldDumpSink{dst: writer, left: w.maxBytes, mark: []byte(mark)}
	dumped := make(chan error, 1)
	go func() {
		// The upload sees EOF only for a whole dump; any other end aborts it, so no partial object is stored.
		err := target.streamer.StreamDump(ctx, inst, target.format.command(inst, mark), sink)
		if err == nil {
			err = sink.finish()
		}
		writer.CloseWithError(err)
		dumped <- err
	}()
	size, uploadErr := uploader.Upload(ctx, target.creds.Bucket, key, reader)
	reader.CloseWithError(uploadErr)
	if dumpErr := <-dumped; dumpErr != nil {
		return 0, fmt.Errorf(whatFailedFormat, target.format.tool, dumpErr)
	}
	return size, uploadErr
}

// wakeForDump wakes the database when the pool put it to sleep: a sleeping one has no Postgres to dump. Only a
// Kubernetes Postgres or DocumentDB database can sleep. A failed or overdue wake fails the backup, which is recorded.
func (w *HeldBackupWriter) wakeForDump(ctx context.Context, inst *domain.DatabaseInstance) error {
	if w.waker == nil || modeOf(inst) != domain.ModeK8s || engineOf(inst) == domain.MySQL {
		return nil
	}
	if err := inst.Infra.Validate(); err != nil {
		return fmt.Errorf("find the cluster of %s to wake it: %w", inst.ProjectID, err)
	}
	ctx, cancel := context.WithTimeout(ctx, w.wakeAfter)
	defer cancel()
	if err := w.waker.WakeCluster(ctx, inst.Namespace, inst.Infra.PostgresCluster()); err != nil {
		return fmt.Errorf("wake the sleeping database before its backup: %w", err)
	}
	return nil
}

// startForDump starts the database when its project's deletion stopped it: a stopped database has nothing to dump.
// It runs after the serverless wake, which a database the pool put to sleep needs to go through the pool.
func (w *HeldBackupWriter) startForDump(ctx context.Context, inst *domain.DatabaseInstance) error {
	if w.starter == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, w.wakeAfter)
	defer cancel()
	if err := w.starter.StartForBackup(ctx, inst); err != nil {
		return fmt.Errorf("start the stopped database before its backup: %w", err)
	}
	return nil
}

// heldDumpCommand dumps the whole database, end users included: it is the org's own data. A restore leaves the platform schemas (auth, excalibase) out of the new database, but the file an admin downloads holds them whole, end-user password hashes included: the download is admin-only and audited.
// The exec transport alone cannot prove the end: a dropped exec connection reads as success in client-go.
func heldDumpCommand(database, mark string) []string {
	return heldShellCommand("sh", "", mark, nil, []string{"-U", defaultPostgresSuperuser, "-d", database, "--format=custom"}, heldDumpBody)
}

// heldDumpSink passes the dump on under the size cap and holds back the last len(mark) bytes, which must be the
// mark and never reach the object. Its first error sticks: client-go's exec copy drops write errors and returns nil.
type heldDumpSink struct {
	dst  io.Writer
	left int64
	mark []byte
	tail []byte
	err  error
}

func (s *heldDumpSink) Write(p []byte) (int, error) {
	if s.err != nil {
		return 0, s.err
	}
	held := append(bytes.Clone(s.tail), p...)
	pass := len(held) - len(s.mark)
	if pass <= 0 {
		s.tail = held
		return len(p), nil
	}
	if int64(pass) > s.left {
		s.err = errHeldBackupTooBig
		return 0, s.err
	}
	if _, err := s.dst.Write(held[:pass]); err != nil {
		s.err = err
		return 0, err
	}
	s.left -= int64(pass)
	s.tail = held[pass:]
	return len(p), nil
}

// finish says whether the stream that ended carried the whole dump.
func (s *heldDumpSink) finish() error {
	if s.err != nil {
		return s.err
	}
	if !bytes.Equal(s.tail, s.mark) {
		return errHeldBackupIncomplete
	}
	return nil
}

func newHeldMark() (string, error) {
	raw := make([]byte, heldMarkBytes/2)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("make a held backup mark: %w", err)
	}
	return hex.EncodeToString(raw), nil
}

func newHeldBackupID() (string, error) {
	raw := make([]byte, 12)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("make a held backup id: %w", err)
	}
	return "hb-" + hex.EncodeToString(raw), nil
}
