package service

import (
	"context"
	"errors"
	"fmt"
	"net/url"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// whatFailedFormat names the step a promotion was on when it failed.
const whatFailedFormat = "%s: %w"

// ErrPromotionNoBackupStore refuses a promotion on a platform with no backup store. A promoted database is a
// project of its own and is backed up as one; promoting it without backups would leave a database nothing protects.
var ErrPromotionNoBackupStore = errors.New("this platform has no backup store, so a promoted database could not be backed up: promotion is refused")

// promotionBackup is how a promoted database is backed up: the platform's store, schedule and retention, as a new
// project of the same plan gets them.
type promotionBackup struct {
	store         *domain.S3Credentials
	schedule      string
	retentionDays int
}

// promotionBackupPlan is nil when the replica's plan has no backups, and an error when it has and the platform has
// nowhere to put them.
func (s *ProvisioningService) promotionBackupPlan(ctx context.Context, replica *domain.DatabaseInstance) (*promotionBackup, error) {
	tier, err := s.tierConfig(ctx, replica.Tier)
	if err != nil {
		return nil, err
	}
	if !tier.BackupEnabled {
		return nil, nil
	}
	store, ok := s.BackupStorage()
	if !ok || s.backupCreds == nil {
		return nil, ErrPromotionNoBackupStore
	}
	plan := &promotionBackup{store: store, schedule: defaultBackupSchedule, retentionDays: defaultBackupRetentionDays}
	if defaults := s.backupDefaults; defaults != nil {
		plan.schedule, plan.retentionDays = defaults.Schedule, defaults.RetentionDays
	}
	plan.schedule, plan.retentionDays = s.platformBackupPlan(replica.Tier, plan.schedule, plan.retentionDays)
	return plan, nil
}

// rowSettings is what the promoted row records; nil for a replica of a plan with no backups.
func (b *promotionBackup) rowSettings() *storage.PromotionBackup {
	if b == nil {
		return nil
	}
	return &storage.PromotionBackup{Schedule: b.schedule, RetentionDays: b.retentionDays}
}

// clusterOpts is the archive the cluster names: the secret holds the project's own prefix-scoped credential.
func (b *promotionBackup) clusterOpts() *k8s.BackupOpts {
	return &k8s.BackupOpts{
		Schedule: b.schedule, RetentionDays: b.retentionDays,
		EndpointURL: b.store.Endpoint, Bucket: b.store.Bucket, SecretName: k8s.BackupCredentialsSecretName,
	}
}

// setUpBackupStore files the project's own credential and the ObjectStore the archiver writes through, as a new
// project's are, before the cluster names them. A credential already filed by an earlier attempt is kept: the
// prefix may hold backups by now, and minting proves it unused.
func (s *ProvisioningService) setUpBackupStore(ctx context.Context, replica *domain.DatabaseInstance, backup *promotionBackup) error {
	if _, err := s.k8sClient.GetSecret(ctx, replica.Namespace, k8s.BackupCredentialsSecretName); apierrors.IsNotFound(err) {
		creds, err := s.backupCreds.ForNewProject(ctx, backup.store, replica.ProjectID)
		if err != nil {
			return fmt.Errorf("issue the promoted database's backup credential: %w", err)
		}
		data, err := k8s.BackupCredentialsSecretData(creds)
		if err != nil {
			return err
		}
		if err := s.k8sClient.CreateSecret(ctx, replica.Namespace, k8s.BackupCredentialsSecretName, data); err != nil {
			return fmt.Errorf("file the backup credential: %w", err)
		}
	} else if err != nil {
		return fmt.Errorf("read the backup credential: %w", err)
	}
	cluster := backup.clusterOpts()
	store, err := k8s.BuildBackupObjectStore(replica.ProjectID, replica.Namespace, cluster.Store(), cluster.RetentionDays)
	if err != nil {
		return err
	}
	return s.applyOnce(ctx, k8s.ObjectStoreGVR, replica.Namespace, store, "create the backup object store")
}

// scheduleFirstBackup schedules the promoted database's backups and takes the first at once: the copy it was made
// from has no base backup under its own prefix, so its WAL is unusable for recovery until one exists.
func (s *ProvisioningService) scheduleFirstBackup(ctx context.Context, promoted *domain.DatabaseInstance, backup *promotionBackup) error {
	scheduled, err := k8s.BuildFirstScheduledBackup(promoted.Infra, promoted.Namespace, backup.schedule)
	if err != nil {
		return err
	}
	return s.applyOnce(ctx, k8s.CNPGScheduledBackupGVR, promoted.Namespace, scheduled, "schedule the promoted database's backups")
}

// applyOnce creates a resource that an earlier attempt may have made: one that exists is left as it is, since a
// resource that exists cannot be replaced without the version it was read at.
func (s *ProvisioningService) applyOnce(ctx context.Context, gvr schema.GroupVersionResource, namespace string, obj *unstructured.Unstructured, what string) error {
	if _, err := s.k8sClient.GetCRD(ctx, gvr, namespace, obj.GetName()); err == nil {
		return nil
	}
	if err := s.k8sClient.ApplyCRD(ctx, gvr, namespace, obj); err != nil {
		return fmt.Errorf(whatFailedFormat, what, err)
	}
	return nil
}

// ensureOwnerSecret gives the promoted cluster the owner Secret CloudNativePG writes for a cluster it bootstraps,
// which a replica's cluster has none of: later rotations keep it on the owner's password, as they do any project's.
// The password it starts with is a placeholder that the owner login's own rotation replaces.
func (s *ProvisioningService) ensureOwnerSecret(ctx context.Context, promoted, source *domain.DatabaseInstance) error {
	name := clusterOwnerSecretName(promoted.ProjectID)
	_, err := s.k8sClient.GetSecret(ctx, promoted.Namespace, name)
	if err == nil {
		return nil
	}
	if !apierrors.IsNotFound(err) {
		return fmt.Errorf("read the owner secret: %w", err)
	}
	data := ownerSecretData(promoted, source.Username, source.DatabaseName, rotatedPassword(roleAdmin))
	if err := s.k8sClient.CreateSecret(ctx, promoted.Namespace, name, data); err != nil {
		return fmt.Errorf("create the owner secret: %w", err)
	}
	return nil
}

// portAndSlash ends the host part of a connection string to the database port.
const portAndSlash = ":5432/"

// ownerSecretData is the Secret in the shape CloudNativePG gives an application owner, so syncClusterOwnerSecret
// finds and rewrites every key that carries the password.
func ownerSecretData(inst *domain.DatabaseInstance, username, database, password string) map[string][]byte {
	service := inst.Infra.PostgresCluster() + "-rw"
	fqdn := service + "." + inst.Namespace + ".svc"
	userinfo := encodedUserinfoPassword(username, password)
	jdbc := "?user=" + url.QueryEscape(username) + "&password=" + url.QueryEscape(password)
	return map[string][]byte{
		recordUsernameKey: []byte(username), "user": []byte(username), recordPasswordKey: []byte(password),
		"dbname": []byte(database), "host": []byte(service), "port": []byte("5432"),
		"uri":           []byte("postgresql://" + userinfo + "@" + service + portAndSlash + database),
		"fqdn-uri":      []byte("postgresql://" + userinfo + "@" + fqdn + portAndSlash + database),
		"jdbc-uri":      []byte("jdbc:postgresql://" + service + portAndSlash + database + jdbc),
		"fqdn-jdbc-uri": []byte("jdbc:postgresql://" + fqdn + portAndSlash + database + jdbc),
		"pgpass":        []byte(service + ":5432:" + database + ":" + username + ":" + pgpassEscape(password) + "\n"),
	}
}
