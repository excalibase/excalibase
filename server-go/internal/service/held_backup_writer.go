package service

import (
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
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// A held backup of a Postgres database (EXC-944) is one pg_dump custom-format object at
// <kind>/<container id>/<database id>/<backup id>.dump in the platform backup bucket: the layout the
// service backup purge removes, and a format pg_restore loads into any new database of the same or a newer major.
const (
	HeldBackupKindDatabase = "database"
	HeldBackupTypePgDump   = "pg_dump"
	heldBackupExtension    = ".dump"
	// DefaultHeldBackupMaxBytes bounds one dump; a bigger one fails and the database's own backups are what is kept.
	DefaultHeldBackupMaxBytes int64 = 20 << 30
	heldBackupTimeout               = 2 * time.Hour
)

// errHeldBackupTooBig is a dump that grew past the size cap.
var errHeldBackupTooBig = errors.New("the dump is over the held backup size cap")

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
}

func NewHeldBackupWriter(records storage.HeldServiceBackupWriter, homes databaseHomes, backups BackupStorageSource, open ObjectUploaderFactory, flags features.Flags) *HeldBackupWriter {
	return &HeldBackupWriter{records: records, homes: homes, storage: backups, open: open, flags: flags,
		streamers: map[domain.DeploymentMode]DumpStreamer{}, maxBytes: DefaultHeldBackupMaxBytes}
}

// SetDumpStreamer is how a database of the mode is reached; a mode with none takes no held backup.
func (w *HeldBackupWriter) SetDumpStreamer(mode domain.DeploymentMode, streamer DumpStreamer) {
	w.streamers[mode] = streamer
}

// SetMaxBytes replaces the size cap of one dump.
func (w *HeldBackupWriter) SetMaxBytes(limit int64) { w.maxBytes = limit }

// heldTarget is a database a held backup can be taken of, with where it goes.
type heldTarget struct {
	streamer DumpStreamer
	creds    *domain.S3Credentials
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
	start, err := w.begin(ctx, container.ID, inst.ProjectID, target.creds.Bucket)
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
	if !features.Enabled(ctx, w.flags, features.HeldBackupWriter) {
		return heldTarget{}, false
	}
	// MySQL and DocumentDB have no held backup format yet; their own backups are what is kept.
	if engineOf(inst) != domain.PostgreSQL || inst.DocumentDB || inst.DatabaseName == "" {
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
	return heldTarget{streamer: streamer, creds: creds}, true
}

func (w *HeldBackupWriter) begin(ctx context.Context, containerID, databaseID, bucket string) (storage.HeldServiceBackupStart, error) {
	id, err := newHeldBackupID()
	if err != nil {
		return storage.HeldServiceBackupStart{}, err
	}
	key := HeldBackupKindDatabase + "/" + containerID + "/" + databaseID + "/" + id + heldBackupExtension
	start := storage.HeldServiceBackupStart{ID: id, ContainerID: containerID, ServiceID: databaseID, Kind: HeldBackupKindDatabase,
		Type: HeldBackupTypePgDump, Location: "s3://" + bucket + "/" + key}
	return start, w.records.BeginHeldServiceBackup(ctx, start)
}

// dumpAndRecord streams the dump into the object and ends the record either way.
func (w *HeldBackupWriter) dumpAndRecord(ctx context.Context, inst *domain.DatabaseInstance, target heldTarget, start storage.HeldServiceBackupStart) error {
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
	uploader, err := w.open(ctx, target.creds)
	if err != nil {
		return 0, fmt.Errorf("open the backup store for a held backup: %w", err)
	}
	key := start.Location[len("s3://"+target.creds.Bucket+"/"):]
	reader, writer := io.Pipe()
	dumped := make(chan error, 1)
	go func() {
		err := target.streamer.StreamDump(ctx, inst, heldDumpCommand(inst.DatabaseName), &cappedWriter{dst: writer, left: w.maxBytes})
		writer.CloseWithError(err)
		dumped <- err
	}()
	size, uploadErr := uploader.Upload(ctx, target.creds.Bucket, key, reader)
	reader.CloseWithError(uploadErr)
	if dumpErr := <-dumped; dumpErr != nil {
		return 0, fmt.Errorf("pg_dump: %w", dumpErr)
	}
	return size, uploadErr
}

// heldDumpCommand dumps the whole database, end users included: the platform keeps it to restore, it is never a download.
func heldDumpCommand(database string) []string {
	return []string{"pg_dump", "-U", defaultPostgresSuperuser, "-d", database, "--format=custom"}
}

// cappedWriter fails once more than left bytes are written, so a dump cannot outgrow the cap.
type cappedWriter struct {
	dst  io.Writer
	left int64
}

func (c *cappedWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > c.left {
		return 0, errHeldBackupTooBig
	}
	c.left -= int64(len(p))
	return c.dst.Write(p)
}

func newHeldBackupID() (string, error) {
	raw := make([]byte, 12)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("make a held backup id: %w", err)
	}
	return "hb-" + hex.EncodeToString(raw), nil
}
