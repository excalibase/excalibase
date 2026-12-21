package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/objectcreds"
)

var (
	// ErrBackupCredentialsNotConfigured refuses a Kubernetes project with
	// backups when nothing can mint its temporary credentials. The platform
	// key is never a substitute (EXC-476).
	ErrBackupCredentialsNotConfigured = errors.New("backups need temporary object-store credentials, but no provider is configured (BACKUP_CREDENTIALS_PROVIDER)")
	// ErrBackupPrefixInUse refuses to hand a project a prefix that already
	// holds objects, such as a deleted project's retained backups.
	ErrBackupPrefixInUse = errors.New("the project's backup prefix already holds objects")
	// ErrBackupCredentialsUnavailable is a mint or prefix check that failed on
	// the platform's side; the cause is logged, not returned.
	ErrBackupCredentialsUnavailable = errors.New("backup credentials could not be issued")
	// ErrBackupStoreChosenByPlatform refuses a request that names its own
	// object store: where backups go is the platform's decision.
	ErrBackupStoreChosenByPlatform = errors.New("backup storage is chosen by the platform; remove backup.s3 from the request")
)

// BackupCredentialIssuerConfig wires the issuer.
type BackupCredentialIssuerConfig struct {
	Minter objectcreds.Minter
	// OpenStore opens the store with the platform key, to prove a prefix is
	// unused before it is handed out.
	OpenStore ObjectDeleterFactory
	// TTL is how long a project's own credentials live; renewal replaces them
	// once less than half is left.
	TTL time.Duration
	// RenewWithin is the life a login must have left to be left alone; zero is half of TTL. The
	// old login still works for this long after its replacement arrives.
	RenewWithin time.Duration
	// SourceTTL is how long a restore may read its source.
	SourceTTL time.Duration
}

// BackupCredentialIssuer hands each project temporary credentials for its own
// backup prefix. The platform key it derives them from never leaves the
// platform namespace.
type BackupCredentialIssuer struct {
	cfg BackupCredentialIssuerConfig
}

// NewBackupCredentialIssuer refuses a configuration that could not issue.
func NewBackupCredentialIssuer(cfg BackupCredentialIssuerConfig) (*BackupCredentialIssuer, error) {
	switch {
	case cfg.Minter == nil:
		return nil, errors.New("backup credentials: no minter")
	case cfg.OpenStore == nil:
		return nil, errors.New("backup credentials: no store to check prefixes with")
	case cfg.TTL <= 0 || cfg.TTL > objectcreds.MaxTTL:
		return nil, fmt.Errorf("backup credentials: lifetime %s outside (0, %s]", cfg.TTL, objectcreds.MaxTTL)
	case cfg.RenewWithin < 0 || cfg.RenewWithin > cfg.TTL:
		return nil, fmt.Errorf("backup credentials: renewal window %s outside [0, %s]", cfg.RenewWithin, cfg.TTL)
	case cfg.SourceTTL <= 0 || cfg.SourceTTL > objectcreds.MaxTTL:
		return nil, fmt.Errorf("backup credentials: restore lifetime %s outside (0, %s]", cfg.SourceTTL, objectcreds.MaxTTL)
	}
	return &BackupCredentialIssuer{cfg: cfg}, nil
}

// RenewWithin is how close to expiry a project's credentials are renewed.
func (i *BackupCredentialIssuer) RenewWithin() time.Duration {
	if i.cfg.RenewWithin > 0 {
		return i.cfg.RenewWithin
	}
	return i.cfg.TTL / 2
}

// ForNewProject proves the project's prefix unused, then mints read-write
// credentials confined to it.
func (i *BackupCredentialIssuer) ForNewProject(ctx context.Context, store *domain.S3Credentials, projectID string) (*domain.S3Credentials, error) {
	return i.ForNewPrefix(ctx, store, projectID, k8s.BarmanObjectPrefix(projectID))
}

// ForNewPrefix proves prefix unused, then mints read-write credentials
// confined to it for projectID.
func (i *BackupCredentialIssuer) ForNewPrefix(ctx context.Context, store *domain.S3Credentials, projectID, prefix string) (*domain.S3Credentials, error) {
	if err := i.ensurePrefixUnused(ctx, store, projectID, prefix); err != nil {
		return nil, err
	}
	return i.mint(ctx, store, projectID, prefix, objectcreds.ReadWrite, i.cfg.TTL)
}

// ForMovedPrefix is ForNewPrefix for a running project changing stores: what
// the platform itself already wrote under prefix+ownDir does not count.
func (i *BackupCredentialIssuer) ForMovedPrefix(ctx context.Context, store *domain.S3Credentials, projectID, prefix, ownDir string) (*domain.S3Credentials, error) {
	if err := i.ensurePrefixHoldsOnly(ctx, store, projectID, prefix, prefix+ownDir); err != nil {
		return nil, err
	}
	return i.mint(ctx, store, projectID, prefix, objectcreds.ReadWrite, i.cfg.TTL)
}

// Renew mints fresh read-write credentials for a running project's prefix.
func (i *BackupCredentialIssuer) Renew(ctx context.Context, store *domain.S3Credentials, projectID string) (*domain.S3Credentials, error) {
	return i.RenewPrefix(ctx, store, projectID, k8s.BarmanObjectPrefix(projectID))
}

// RenewPrefix mints fresh read-write credentials for prefix.
func (i *BackupCredentialIssuer) RenewPrefix(ctx context.Context, store *domain.S3Credentials, projectID, prefix string) (*domain.S3Credentials, error) {
	return i.mint(ctx, store, projectID, prefix, objectcreds.ReadWrite, i.cfg.TTL)
}

// ForRestoreSource mints read-only credentials for the source's prefix.
func (i *BackupCredentialIssuer) ForRestoreSource(ctx context.Context, store *domain.S3Credentials, sourceProjectID string) (*domain.S3Credentials, error) {
	return i.ForRestoreSourcePrefix(ctx, store, sourceProjectID, k8s.BarmanObjectPrefix(sourceProjectID))
}

// ForRestoreSourcePrefix mints read-only credentials for a source's prefix.
func (i *BackupCredentialIssuer) ForRestoreSourcePrefix(ctx context.Context, store *domain.S3Credentials, sourceProjectID, prefix string) (*domain.S3Credentials, error) {
	return i.mint(ctx, store, sourceProjectID, prefix, objectcreds.ReadOnly, i.cfg.SourceTTL)
}

func (i *BackupCredentialIssuer) mint(ctx context.Context, store *domain.S3Credentials, projectID, prefix string, access objectcreds.Access, ttl time.Duration) (*domain.S3Credentials, error) {
	if store == nil {
		return nil, ErrBackupStorageNotConfigured
	}
	creds, err := i.cfg.Minter.Mint(ctx, objectcreds.Parent{
		AccessKeyID: store.AccessKeyID, SecretAccessKey: store.SecretAccessKey,
		Endpoint: store.Endpoint, Bucket: store.Bucket, Region: store.Region,
	}, objectcreds.Scope{Prefix: prefix, Access: access, TTL: ttl})
	if err != nil {
		return nil, unavailable(projectID, "mint", err)
	}
	return &domain.S3Credentials{
		AccessKeyID:     creds.AccessKeyID,
		SecretAccessKey: creds.SecretAccessKey,
		SessionToken:    creds.SessionToken,
		ExpiresAt:       creds.ExpiresAt,
		IssuedBy:        k8s.BackupKeyFingerprint(store),
		Bucket:          store.Bucket,
		Region:          store.Region,
		Endpoint:        store.Endpoint,
	}, nil
}

// ensurePrefixUnused stands in for barman-cloud-check-wal-archive, which the
// clusters skip because a prefix-scoped credential cannot run it.
func (i *BackupCredentialIssuer) ensurePrefixUnused(ctx context.Context, store *domain.S3Credentials, projectID, prefix string) error {
	return i.ensurePrefixHoldsOnly(ctx, store, projectID, prefix, "")
}

// ensurePrefixHoldsOnly refuses a prefix holding any object outside allowed;
// an empty allowed refuses every object.
func (i *BackupCredentialIssuer) ensurePrefixHoldsOnly(ctx context.Context, store *domain.S3Credentials, projectID, prefix, allowed string) error {
	if store == nil {
		return ErrBackupStorageNotConfigured
	}
	objects, err := i.cfg.OpenStore(ctx, store)
	if err != nil {
		return unavailable(projectID, "open the backup store", err)
	}
	pageSize := int32(1)
	if allowed != "" {
		pageSize = maxDeleteBatch
	}
	for token := ""; ; {
		keys, next, err := objects.ListKeys(ctx, store.Bucket, prefix, token, pageSize)
		if err != nil {
			return unavailable(projectID, "check the backup prefix", err)
		}
		for _, key := range keys {
			if allowed == "" || !strings.HasPrefix(key, allowed) {
				return fmt.Errorf(namedFormat, ErrBackupPrefixInUse, prefix)
			}
		}
		if next == "" {
			return nil
		}
		token = next
	}
}

// unavailable logs why credentials could not be issued and returns only that
// they could not: store addresses and provider errors stay in the log.
func unavailable(projectID, step string, cause error) error {
	log.Printf("ERROR: backup credentials for %s: %s: %v", projectID, step, cause)
	return fmt.Errorf("%w for %s", ErrBackupCredentialsUnavailable, projectID)
}
