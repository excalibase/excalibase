package service

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"strings"

	utilexec "k8s.io/client-go/util/exec"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// A held backup of an app's disk (EXC-944) is one gzipped tar of the disk's files, entries relative to the disk's root
// ("./", "./sub/file"), with the owners and modes the app wrote, at app_disk/<container>/<app id>/<id>.tar.gz in the
// platform backup bucket. It is the app's data volume and nothing else: not its image, settings or environment. A restore
// unpacks it into an empty disk. An app that keeps no data on a volume is recorded too, as app_no_disk with no object,
// so a removed app is never missing from the list: a held backup that failed is FAILED, and a missing one is a bug.
const shellSignalExit = 126

const (
	HeldBackupKindAppDisk    = "app_disk"
	HeldBackupTypeAppDisk    = "app_disk_tar"
	HeldBackupTypeAppNoDisk  = "app_no_disk"
	heldAppDiskExtension     = ".tar.gz"
	heldNoBackupStoreReason  = "no platform backup store is configured"
	heldNoDiskStreamerReason = "no way to read an app disk is wired for this deployment mode"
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
	// namespaces confirms a project's namespace is gone before its last copy; nil never does.
	namespaces k8s.NamespaceProber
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
			failures = append(failures, fmt.Errorf("hold the disk of app %s: %w", app.ID, refusalForCustomer(inst.ProjectID, app.ID, err)))
		}
	}
	return errors.Join(failures...)
}

func (w *HeldAppDiskWriter) holdApp(ctx context.Context, inst *domain.DatabaseInstance, containerID string, app *apphost.App) error {
	completed, err := w.records.SettleHeldServiceBackups(ctx, HeldBackupKindAppDisk, app.ID)
	if err != nil || completed {
		return err
	}
	if app.Disk != nil && namespaceGoneFor(ctx, w.namespaces, inst) {
		return w.recordAppDiskLost(ctx, inst, containerID, app)
	}
	streamer := w.streamers[modeOf(inst)]
	hasDisk, probeErr := w.hasDisk(ctx, inst, app, streamer)
	if probeErr == nil && !hasDisk {
		return w.recordNoDisk(ctx, inst, containerID, app)
	}
	if probeErr != nil {
		return probeErr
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
	case !ok || creds == nil || creds.Bucket == "":
		err = classified(errHeldSkipped, errors.New(heldNoBackupStoreReason))
	case streamer == nil:
		err = classified(errHeldSkipped, errors.New(heldNoDiskStreamerReason))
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
	if errors.Is(err, errHeldTransient) {
		// The app's data has no other copy: a failure that may pass is retried by the removal, never recorded as final.
		// The retry's settle step marks this RUNNING record FAILED.
		log.Printf("held backup %s of app %s of %s will be retried: %v", start.ID, app.ID, inst.ProjectID, err)
		return err
	}
	if err != nil {
		return w.failRecord(ctx, inst, app, start, err)
	}
	return w.records.FinishHeldServiceBackup(ctx, start.ID, size)
}

func (w *HeldAppDiskWriter) failRecord(ctx context.Context, inst *domain.DatabaseInstance, app *apphost.App, start storage.HeldServiceBackupStart, cause error) error {
	log.Printf("held backup %s of app %s of %s failed: %v", start.ID, app.ID, inst.ProjectID, cause)
	return w.records.FailHeldServiceBackup(ctx, start.ID, heldReason(cause))
}

// heldReason is the text of a FAILED record. A final or skipped one starts with its prefix, which settling reads as
// "nothing more to take": a retry after the disk is gone must not record an app with no disk. The text is made safe for
// the database first: tar's stderr carries tenant file names, which may be invalid UTF-8 or hold a NUL.
func heldReason(cause error) string {
	reason := strings.ReplaceAll(strings.ToValidUTF8(cause.Error(), "?"), "\x00", "")
	switch {
	case errors.Is(cause, errHeldFinal):
		return heldFinalPrefix + reason
	case errors.Is(cause, errHeldSkipped):
		return heldSkippedPrefix + reason
	}
	return reason
}

// upload streams the disk as a tar through gzip into the object. The object is stored only for a tar that ended whole.
func (w *HeldAppDiskWriter) upload(ctx context.Context, inst *domain.DatabaseInstance, app *apphost.App, streamer AppDiskStreamer, creds *domain.S3Credentials, start storage.HeldServiceBackupStart) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, heldBackupTimeout)
	defer cancel()
	uploader, err := w.open(ctx, creds)
	if err != nil {
		return 0, classified(errHeldTransient, fmt.Errorf("open the backup store for a held backup: %w", err))
	}
	reader, writer := io.Pipe()
	produced, readEnded := make(chan error, 1), make(chan struct{})
	go func() {
		err := w.produce(ctx, inst, app, streamer, writer)
		close(readEnded)
		writer.CloseWithError(err)
		produced <- err
	}()
	size, uploadErr := uploader.Upload(ctx, creds.Bucket, start.Location[len("s3://"+creds.Bucket+"/"):], reader)
	select {
	case <-readEnded:
		// The reader ended first and the store's error is its own failure passed on.
		reader.Close()
	default:
		if uploadErr != nil {
			// A store that is gone must not have the whole disk read for nothing.
			reader.CloseWithError(uploadErr)
			cancel()
			<-produced
			return 0, classified(errHeldTransient, fmt.Errorf("store the disk of app %s: %w", app.ID, uploadErr))
		}
		reader.Close()
	}
	return size, classifyAppDiskRead(<-produced, uploadErr, app.ID)
}

// errHeldTransient marks a failure that may pass: the removal retries the step instead of recording a final failure.
var errHeldTransient = errors.New("a failure that may pass")

// errHeldFinal marks a failure that a retry would only repeat; it is recorded FAILED and the removal goes on.
var errHeldFinal = errors.New("a failure a retry would repeat")

// classifiedError says which way an error goes, and reads as the error it carries.
type classifiedError struct{ class, err error }

func classified(class, err error) error { return &classifiedError{class, err} }

func (c *classifiedError) Error() string   { return c.err.Error() }
func (c *classifiedError) Unwrap() []error { return []error{c.class, c.err} }

// errHeldSkipped marks a disk that was not read because nothing here could read or store it.
var errHeldSkipped = errors.New("a disk that could not be read here")

// heldSkippedPrefix starts the reason of a skipped one.
const heldSkippedPrefix = "skipped: "

// heldFinalPrefix starts the reason of a final failure, so a retried removal does not read the disk again for it.
const heldFinalPrefix = "final: "

// classifyAppDiskRead says how a disk's read ended. Every error is transient unless it is one of the few known to
// repeat: the size cap, a tar that is not whole, and tar exiting non-zero (an unreadable file). A dropped exec stream
// (Kubernetes, wrapped with ErrAppDiskJob), a busy claim, a pod, a deadline, cleanup and the store all pass or may pass.
func classifyAppDiskRead(readErr, uploadErr error, appID string) error {
	switch {
	case isFinalDiskRead(readErr):
		return classified(errHeldFinal, fmt.Errorf("read the disk of app %s: %w", appID, readErr))
	case readErr != nil:
		return classified(errHeldTransient, fmt.Errorf("read the disk of app %s: %w", appID, readErr))
	case uploadErr != nil:
		return classified(errHeldTransient, fmt.Errorf("store the disk of app %s: %w", appID, uploadErr))
	}
	return nil
}

func isFinalDiskRead(err error) bool {
	var exited utilexec.ExitError
	switch {
	case err == nil:
		return false
	case errors.Is(err, errHeldBackupTooBig), errors.Is(err, errTarIncomplete):
		return true
	case errors.As(err, &exited):
		// tar's own failure is a status below 126; 126 and up is the process killed (137 is SIGKILL: an eviction, a drain,
		// the memory limit), which a retry may not meet.
		return exited.ExitStatus() > 0 && exited.ExitStatus() < shellSignalExit
	}
	// A stream that ends without its mark is final where the tar is read directly; on Kubernetes it is a dropped exec.
	return errors.Is(err, errHeldBackupIncomplete) && !errors.Is(err, k8s.ErrAppDiskJob)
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

// HeldDiskRefusedFormat is what a customer reads when the cluster would not start the pod that copies an app's disk
// (pod security, quota): our own sentence, the kind only. The project is kept, since nothing is deleted without the
// copy unless the caller chose to delete the backups.
const HeldDiskRefusedFormat = "the project was kept: the copy of an app's disk could not be made, because the cluster refused to start it (%s). Try again later, or delete the project with its backups"

// refusalForCustomer swaps a refused pod's error for the sentence above, keeping the transient class so the removal
// retries, and logs the cluster's own words. Any other error passes as it is.
func refusalForCustomer(projectID, appID string, err error) error {
	var refused *k8s.PodRefusedError
	if !errors.As(err, &refused) {
		return err
	}
	log.Printf("held backup of app %s of %s: the cluster refused the reader pod: %s", appID, projectID, refused.Detail)
	return classified(errHeldTransient, fmt.Errorf(HeldDiskRefusedFormat, refused.Kind))
}
