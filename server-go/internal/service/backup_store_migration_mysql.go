package service

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/metrics"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const (
	// mocoCronJobLooks and mocoCronJobPause bound the wait for MOCO to rewrite
	// its backup CronJob from the policy; it normally takes a moment.
	mocoCronJobLooks = 10
	mocoCronJobPause = 2 * time.Second
)

// moveMySQLToStore moves a MySQL (MOCO) project from the store its credential
// Secret names to the platform's current one, the same way moveToStore moves a
// CloudNativePG project. MOCO keeps the bucket in the project's BackupPolicy
// (and the CronJob it renders from it), so that is what is repointed. It never
// reads, copies or deletes anything in the old store. Order, so a failure is
// retried by the next pass: prove the new prefix holds no backups and mint for it,
// repoint the BackupPolicy, then write the Secret, which marks the move done.
// The first full backup is then requested on the new store.
func (r *BackupCredentialRenewer) moveMySQLToStore(ctx context.Context, inst *domain.DatabaseInstance, held projectCredentials, current map[string][]byte, store *domain.S3Credentials) error {
	oldBucket, oldEndpoint := string(current[k8s.BackupCredentialsBucketKey]), string(current[k8s.BackupCredentialsEndpointKey])
	policy, err := r.cfg.Kube.GetCRD(ctx, k8s.MOCOBackupPolicyGVR, inst.Namespace, k8s.MySQLBackupPolicyName(inst.Infra))
	if err != nil {
		return fmt.Errorf("read the backup policy: %w", err)
	}
	creds, err := r.cfg.Issuer.ForMovedPrefix(ctx, store, inst.ProjectID, held.prefix, mysqlShippedDir+"/")
	if err != nil {
		return err
	}
	data, err := held.render(creds)
	if err != nil {
		return err
	}
	target := k8s.MySQLBackupStore{Bucket: store.Bucket, Endpoint: store.Endpoint, Region: store.Region}
	moved, err := k8s.RepointMySQLBackupPolicy(policy, target)
	if err != nil {
		return err
	}
	if err := r.cfg.Kube.UpdateCRD(ctx, k8s.MOCOBackupPolicyGVR, inst.Namespace, moved); err != nil {
		return fmt.Errorf("repoint the backup policy: %w", err)
	}
	if err := r.cfg.Kube.UpdateSecret(ctx, inst.Namespace, held.secret, data); err != nil {
		return fmt.Errorf("write the MySQL backup credentials: %w", err)
	}
	metrics.SetBackupCredentialsExpiry(inst.ProjectID, creds.ExpiresAt)
	log.Printf("backup store moved: MySQL project %s now backs up to bucket %q at %q (was bucket %q at %q); backups taken before stay in the old store, are not deleted and cannot be restored from the platform; point-in-time recovery restarts from the first full backup on the new store (%s)",
		inst.ProjectID, store.Bucket, store.Endpoint, oldBucket, oldEndpoint, r.requestFirstMySQLBackup(ctx, inst, target))
	return nil
}

// requestFirstMySQLBackup starts a full backup on the new store at once and
// says what happened. A project that is not running, a CronJob MOCO has not
// yet rewritten (a run from it would still write to the old bucket), or a
// failed request is left to the project's schedule: the move stands either
// way, and nothing undoes it.
func (r *BackupCredentialRenewer) requestFirstMySQLBackup(ctx context.Context, inst *domain.DatabaseInstance, store k8s.MySQLBackupStore) string {
	if !domain.IsActive(inst.Status) {
		return "first backup left to the schedule: the project is not running"
	}
	cron, ok := r.awaitCronJobOn(ctx, inst, store)
	if !ok {
		return "first backup left to the schedule: MOCO had not yet pointed its backup job at the new store"
	}
	job, err := k8s.BuildManualMySQLBackupJob(cron, r.cfg.Now())
	if err == nil {
		err = r.cfg.Kube.ApplyCRD(ctx, k8s.JobGVR, inst.Namespace, job)
	}
	if err != nil {
		log.Printf("ERROR: backup store move: project %s: first backup could not be requested: %v", inst.ProjectID, err)
		return "first backup left to the schedule: the request failed"
	}
	return "first backup requested as " + job.GetName()
}

// awaitCronJobOn waits a bounded time for MOCO's CronJob to name store.
func (r *BackupCredentialRenewer) awaitCronJobOn(ctx context.Context, inst *domain.DatabaseInstance, store k8s.MySQLBackupStore) (*unstructured.Unstructured, bool) {
	for look := 0; look < mocoCronJobLooks; look++ {
		if look > 0 {
			r.pauseFor(ctx, mocoCronJobPause)
		}
		if ctx.Err() != nil {
			return nil, false
		}
		cron, err := r.cfg.Kube.GetCRD(ctx, k8s.CronJobGVR, inst.Namespace, k8s.MySQLBackupCronJobName(inst.Infra))
		if err == nil && k8s.MySQLBackupCronJobUsesStore(cron, store) {
			return cron, true
		}
	}
	return nil, false
}

func (r *BackupCredentialRenewer) pauseFor(ctx context.Context, d time.Duration) {
	if r.pause != nil {
		r.pause(ctx, d)
		return
	}
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}
