package service

import (
	"context"
	"fmt"
	"log"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/metrics"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// firstBackupStampLayout names the first backup on a new store like any
// other manual backup, so the backup list shows it.
const firstBackupStampLayout = "20060102-150405"

// moveToStore moves a CloudNativePG project from the store its credential
// Secret names to the platform's current one, after the install switched
// stores. It never reads, copies or deletes anything in the old store: those
// backups stay where they are. Steps, in an order a failure can be retried
// from: prove the project's prefix unused in the new store and mint for it,
// repoint the ObjectStore, then write the Secret, which is what marks the move
// done (a failed earlier step leaves the Secret on the old store, so the next
// pass tries again). The first full backup is then requested on the new store.
func (r *BackupCredentialRenewer) moveToStore(ctx context.Context, inst *domain.DatabaseInstance, held projectCredentials, current map[string][]byte, store *domain.S3Credentials) error {
	oldBucket, oldEndpoint := string(current[k8s.BackupCredentialsBucketKey]), string(current[k8s.BackupCredentialsEndpointKey])
	objectStore, err := r.archiveStoreOf(ctx, inst)
	if err != nil {
		return err
	}
	creds, err := r.cfg.Issuer.ForNewPrefix(ctx, store, inst.ProjectID, held.prefix)
	if err != nil {
		return err
	}
	data, err := held.render(creds)
	if err != nil {
		return err
	}
	moved, err := k8s.RepointObjectStore(objectStore, store.Bucket, store.Endpoint)
	if err != nil {
		return err
	}
	if err := r.cfg.Kube.UpdateCRD(ctx, k8s.ObjectStoreGVR, inst.Namespace, moved); err != nil {
		return fmt.Errorf("repoint backup object store: %w", err)
	}
	if err := r.cfg.Kube.UpdateSecret(ctx, inst.Namespace, held.secret, data); err != nil {
		return fmt.Errorf("write backup credentials: %w", err)
	}
	metrics.SetBackupCredentialsExpiry(inst.ProjectID, creds.ExpiresAt)
	log.Printf("backup store moved: project %s now archives to bucket %q at %q (was bucket %q at %q); backups taken before stay in the old store, are not deleted and cannot be restored from the platform; point-in-time recovery restarts from the first full backup on the new store (%s)",
		inst.ProjectID, store.Bucket, store.Endpoint, oldBucket, oldEndpoint, r.requestFirstBackup(ctx, inst))
	return nil
}

// archiveStoreOf is the ObjectStore the project's cluster archives to now; a
// major upgrade may have given it one other than the default name.
func (r *BackupCredentialRenewer) archiveStoreOf(ctx context.Context, inst *domain.DatabaseInstance) (*unstructured.Unstructured, error) {
	cluster, err := r.cfg.Kube.GetCRD(ctx, k8s.CNPGClusterGVR, inst.Namespace, inst.Infra.PostgresCluster())
	if err != nil {
		return nil, fmt.Errorf(readClusterFormat, err)
	}
	name, _, ok := k8s.ClusterArchive(cluster)
	if !ok {
		return nil, k8s.ErrClusterHasNoArchive
	}
	objectStore, err := r.cfg.Kube.GetCRD(ctx, k8s.ObjectStoreGVR, inst.Namespace, name)
	if err != nil {
		return nil, fmt.Errorf("read backup object store %s: %w", name, err)
	}
	return objectStore, nil
}

// requestFirstBackup asks for a full backup on the new store at once and says
// what happened. A project that is not running, or a request that fails, is
// left to its schedule: the move stands either way, and nothing undoes it.
func (r *BackupCredentialRenewer) requestFirstBackup(ctx context.Context, inst *domain.DatabaseInstance) string {
	if !domain.IsActive(inst.Status) {
		return "first backup left to the schedule: the project is not running"
	}
	name := fmt.Sprintf("%s-backup-%s", inst.Infra.BackupPrefix, r.cfg.Now().Format(firstBackupStampLayout))
	exists, err := r.cfg.Kube.CRDExists(ctx, k8s.CNPGBackupGVR, inst.Namespace, name)
	if err == nil && exists {
		return "first backup already requested as " + name
	}
	if err == nil {
		err = r.cfg.Kube.ApplyCRD(ctx, k8s.CNPGBackupGVR, inst.Namespace, k8s.BuildManualBackup(inst.Infra, inst.Namespace, name))
	}
	if err != nil {
		log.Printf("ERROR: backup store move: project %s: first backup could not be requested: %v", inst.ProjectID, err)
		return "first backup left to the schedule: the request failed"
	}
	return "first backup requested as " + name
}
