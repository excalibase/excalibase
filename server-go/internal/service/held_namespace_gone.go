package service

import (
	"context"
	"errors"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// The record of a held copy that could not be written because the project's namespace was removed first. It is the
// truth and the whole of it: what was in the namespace is gone, no copy was made at removal, and what was copied
// before (earlier backups, completed held copies) is untouched. A record that said less would let a customer believe
// a last copy exists.
const (
	heldDatabaseNamespaceGoneReason = "the project's namespace was gone before the last copy of its database could be written, so no copy was made at removal; earlier backups of it are kept as they were"
	heldAppDiskNamespaceGoneReason  = "the project's namespace was gone before the last copy of this app's disk could be written, so no copy of the disk was made; earlier copies, if any, are kept as they were"
)

var (
	errHeldDatabaseNamespaceGone = errors.New(heldDatabaseNamespaceGoneReason)
	errHeldAppDiskNamespaceGone  = errors.New(heldAppDiskNamespaceGoneReason)
)

// namespaceGoneFor says the namespace of a Kubernetes database is confirmed gone (k8s.NamespaceGone). A single host
// database names a container, not a namespace, and is never asked about.
func namespaceGoneFor(ctx context.Context, probe k8s.NamespaceProber, inst *domain.DatabaseInstance) bool {
	return modeOf(inst) == domain.ModeK8s && k8s.NamespaceGone(ctx, probe, inst.Namespace)
}

// SetNamespaceProber lets the writer tell a namespace removed before the last copy from one it may not read.
func (w *HeldBackupWriter) SetNamespaceProber(probe k8s.NamespaceProber) { w.namespaces = probe }

// SetNamespaceProber lets the writer tell a namespace removed before the last copy from one it may not read.
func (w *HeldAppDiskWriter) SetNamespaceProber(probe k8s.NamespaceProber) { w.namespaces = probe }

// recordAppDiskLost records the disk of an app as FAILED for good: nothing can be read from a namespace that is gone,
// so a retry would only meet the same wall.
func (w *HeldAppDiskWriter) recordAppDiskLost(ctx context.Context, inst *domain.DatabaseInstance, containerID string, app *apphost.App) error {
	creds, _ := w.storage.BackupStorage()
	start, err := w.begin(ctx, inst, containerID, app, creds)
	if errors.Is(err, storage.ErrHeldBackupServiceGone) {
		return nil
	}
	if err != nil {
		return err
	}
	return w.failRecord(ctx, inst, app, start, classified(errHeldFinal, errHeldAppDiskNamespaceGone))
}
