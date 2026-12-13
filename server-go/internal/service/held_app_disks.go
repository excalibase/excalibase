package service

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// A held backup of an app's disk (EXC-944) is one gzipped tar of the disk's files, entries relative to the disk's root
// ("./", "./sub/file"), with the owners and modes the app wrote, at app_disk/<container>/<app id>/<id>.tar.gz in the
// platform backup bucket. It is the app's data volume and nothing else: not its image, settings or environment. A restore
// unpacks it into an empty disk. An app that keeps no data on a volume is recorded too, as app_no_disk with no object,
// so a removed app is never missing from the list: a held backup that failed is FAILED, and a missing one is a bug.
const (
	HeldBackupKindAppDisk    = "app_disk"
	HeldBackupTypeAppDisk    = "app_disk_tar"
	HeldBackupTypeAppNoDisk  = "app_no_disk"
	heldAppDiskExtension     = ".tar.gz"
	heldNoBackupStoreReason  = "no platform backup store is configured"
	heldNoDiskStreamerReason = "no way to read an app disk on this host"
)

// AppDiskStreamer reads an app's disk where it lives.
type AppDiskStreamer interface {
	// AppDiskExists says whether the disk has been created: an app that was never deployed has none.
	AppDiskExists(ctx context.Context, namespace, appID string, disk apphost.AppDisk) (bool, error)
	// StreamAppDisk writes the whole disk as one tar into dst, or fails; a tar that ends early is never reported as done.
	StreamAppDisk(ctx context.Context, namespace, appID string, disk apphost.AppDisk, dst io.Writer) error
}

// heldApps lists the apps of a project.
type heldApps interface {
	List(projectID string) ([]*apphost.App, error)
}

// HeldAppDiskWriter takes the held backup of every app disk of a database's project while its removal tears it down.
type HeldAppDiskWriter struct {
	records   storage.HeldServiceBackupWriter
	homes     databaseHomes
	apps      heldApps
	storage   BackupStorageSource
	open      ObjectUploaderFactory
	flags     features.Flags
	streamers map[domain.DeploymentMode]AppDiskStreamer
	maxBytes  int64
}

func NewHeldAppDiskWriter(records storage.HeldServiceBackupWriter, homes databaseHomes, apps heldApps, backups BackupStorageSource, open ObjectUploaderFactory, flags features.Flags) *HeldAppDiskWriter {
	return &HeldAppDiskWriter{records: records, homes: homes, apps: apps, storage: backups, open: open, flags: flags,
		streamers: map[domain.DeploymentMode]AppDiskStreamer{}, maxBytes: DefaultHeldBackupMaxBytes}
}

// SetStreamer is how an app disk of the mode is read.
func (w *HeldAppDiskWriter) SetStreamer(mode domain.DeploymentMode, streamer AppDiskStreamer) {
	w.streamers[mode] = streamer
}

// SetMaxBytes replaces the size cap of one disk's tar.
func (w *HeldAppDiskWriter) SetMaxBytes(limit int64) { w.maxBytes = limit }

// Write takes the held backup of each app. A disk that cannot be read or stored is recorded FAILED and the removal goes
// on, as for a database; a record that cannot be read or written, or a list of apps that cannot be read, stops the step
// and the removal retries it, because "could not read" must never turn into "nothing to keep".
func (w *HeldAppDiskWriter) Write(ctx context.Context, inst *domain.DatabaseInstance) error {
	if !features.Enabled(ctx, w.flags, features.HeldBackupWriter) {
		return nil
	}
	container, err := w.homes.ProjectForDatabase(ctx, inst.ProjectID)
	if errors.Is(err, storage.ErrContainerNotFound) || (err == nil && container == nil) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("find the container holding %s for its app disks: %w", inst.ProjectID, err)
	}
	apps, err := w.apps.List(inst.ProjectID)
	if err != nil {
		return fmt.Errorf("list the apps of %s: %w", inst.ProjectID, err)
	}
	var failures []error
	for _, app := range apps {
		if err := w.holdApp(ctx, inst, container.ID, app); err != nil {
			failures = append(failures, fmt.Errorf("hold the disk of app %s: %w", app.ID, err))
		}
	}
	return errors.Join(failures...)
}

func (w *HeldAppDiskWriter) holdApp(ctx context.Context, inst *domain.DatabaseInstance, containerID string, app *apphost.App) error {
	completed, err := w.records.SettleHeldServiceBackups(ctx, HeldBackupKindAppDisk, app.ID)
	if err != nil || completed {
		return err
	}
	streamer := w.streamers[modeOf(inst)]
	hasDisk, probeErr := w.hasDisk(ctx, inst, app, streamer)
	if probeErr == nil && !hasDisk {
		return w.recordNoDisk(ctx, inst, containerID, app)
	}
	creds, ok := w.storage.BackupStorage()
	start, err := w.begin(ctx, inst, containerID, app, creds)
	if errors.Is(err, storage.ErrHeldBackupServiceGone) {
		return nil
	}
	if err != nil {
		return err
	}
	switch {
	case probeErr != nil:
		err = probeErr
	case !ok || creds == nil || creds.Bucket == "":
		err = errors.New(heldNoBackupStoreReason)
	case streamer == nil:
		err = errors.New(heldNoDiskStreamerReason)
	default:
		return w.streamAndRecord(ctx, inst, app, streamer, creds, start)
	}
	return w.failRecord(ctx, inst, app, start, err)
}

// hasDisk says whether the app has data on a volume to keep. An app that declares none, or whose volume was never made,
// has nothing to back up; a volume that cannot be asked about is an error, never "none".
func (w *HeldAppDiskWriter) hasDisk(ctx context.Context, inst *domain.DatabaseInstance, app *apphost.App, streamer AppDiskStreamer) (bool, error) {
	if app.Disk == nil {
		return false, nil
	}
	if streamer == nil {
		return true, nil
	}
	exists, err := streamer.AppDiskExists(ctx, inst.Namespace, app.ID, *app.Disk)
	if err != nil {
		return false, fmt.Errorf("find the disk of app %s: %w", app.ID, err)
	}
	return exists, nil
}

func (w *HeldAppDiskWriter) recordNoDisk(ctx context.Context, inst *domain.DatabaseInstance, containerID string, app *apphost.App) error {
	id, err := newHeldBackupID()
	if err != nil {
		return err
	}
	start := storage.HeldServiceBackupStart{ID: id, ContainerID: containerID, DatabaseID: inst.ProjectID, ServiceID: app.ID,
		Kind: HeldBackupKindAppDisk, Type: HeldBackupTypeAppNoDisk}
	if err := w.records.BeginHeldServiceBackup(ctx, start); errors.Is(err, storage.ErrHeldBackupServiceGone) {
		return nil
	} else if err != nil {
		return err
	}
	return w.records.FinishHeldServiceBackup(ctx, id, 0)
}

func (w *HeldAppDiskWriter) begin(ctx context.Context, inst *domain.DatabaseInstance, containerID string, app *apphost.App, creds *domain.S3Credentials) (storage.HeldServiceBackupStart, error) {
	id, err := newHeldBackupID()
	if err != nil {
		return storage.HeldServiceBackupStart{}, err
	}
	start := storage.HeldServiceBackupStart{ID: id, ContainerID: containerID, DatabaseID: inst.ProjectID, ServiceID: app.ID,
		Kind: HeldBackupKindAppDisk, Type: HeldBackupTypeAppDisk}
	if creds != nil && creds.Bucket != "" {
		start.Location = "s3://" + creds.Bucket + "/" + heldAppDiskKey(containerID, app.ID, id)
	}
	return start, w.records.BeginHeldServiceBackup(ctx, start)
}

func heldAppDiskKey(containerID, appID, id string) string {
	return HeldBackupKindAppDisk + "/" + containerID + "/" + appID + "/" + id + heldAppDiskExtension
}

func (w *HeldAppDiskWriter) streamAndRecord(ctx context.Context, inst *domain.DatabaseInstance, app *apphost.App, streamer AppDiskStreamer, creds *domain.S3Credentials, start storage.HeldServiceBackupStart) error {
	size, err := w.upload(ctx, inst, app, streamer, creds, start)
	if err != nil {
		return w.failRecord(ctx, inst, app, start, err)
	}
	return w.records.FinishHeldServiceBackup(ctx, start.ID, size)
}

func (w *HeldAppDiskWriter) failRecord(ctx context.Context, inst *domain.DatabaseInstance, app *apphost.App, start storage.HeldServiceBackupStart, cause error) error {
	log.Printf("held backup %s of app %s of %s failed: %v", start.ID, app.ID, inst.ProjectID, cause)
	return w.records.FailHeldServiceBackup(ctx, start.ID, cause.Error())
}

// upload streams the disk as a tar through gzip into the object. The object is stored only for a tar that ended whole.
func (w *HeldAppDiskWriter) upload(ctx context.Context, inst *domain.DatabaseInstance, app *apphost.App, streamer AppDiskStreamer, creds *domain.S3Credentials, start storage.HeldServiceBackupStart) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, heldBackupTimeout)
	defer cancel()
	uploader, err := w.open(ctx, creds)
	if err != nil {
		return 0, fmt.Errorf("open the backup store for a held backup: %w", err)
	}
	reader, writer := io.Pipe()
	produced := make(chan error, 1)
	go func() {
		err := w.produce(ctx, inst, app, streamer, writer)
		writer.CloseWithError(err)
		produced <- err
	}()
	size, uploadErr := uploader.Upload(ctx, creds.Bucket, start.Location[len("s3://"+creds.Bucket+"/"):], reader)
	reader.CloseWithError(uploadErr)
	if err := <-produced; err != nil {
		return 0, fmt.Errorf("read the disk of app %s: %w", app.ID, err)
	}
	return size, uploadErr
}

func (w *HeldAppDiskWriter) produce(ctx context.Context, inst *domain.DatabaseInstance, app *apphost.App, streamer AppDiskStreamer, dst io.Writer) error {
	zipped, err := gzip.NewWriterLevel(dst, gzip.BestSpeed)
	if err != nil {
		return err
	}
	check := newTarCheck(zipped)
	err = streamer.StreamAppDisk(ctx, inst.Namespace, app.ID, *app.Disk, &capWriter{dst: check, left: w.maxBytes})
	if err != nil {
		check.abandon()
		return err
	}
	if err := check.finish(); err != nil {
		return err
	}
	return zipped.Close()
}
