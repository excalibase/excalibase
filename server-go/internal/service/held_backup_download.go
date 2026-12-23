package service

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/storagesvc"
)

// HeldDownloadLinkTTL is how long a download link works to start a download; a transfer that has started runs as long
// as it needs.
const HeldDownloadLinkTTL = 15 * time.Minute

// heldLinkKeyDomain separates the key of held-backup links from every other use of the backup store's secret.
const heldLinkKeyDomain = "excalibase-held-backup-links-v1"

const (
	auditHeldBackupDownload = "held_backup.download"
	auditHeldDownloadStart  = "held_backup.download.start"
	defaultFilePart         = "backup"
)

var (
	// ErrHeldNotDownloadable is a held backup that is not one stored object (held files are many).
	ErrHeldNotDownloadable = errors.New("this held backup is not a single file, so it has no download")
	// ErrHeldLinkNotFound is every refusal of a download link: bad or expired token, or no such backup to read now.
	ErrHeldLinkNotFound = errors.New("held backup link not found")
)

// HeldBackupSupport says what can be done with a held backup.
type HeldBackupSupport struct {
	Restorable   bool
	Downloadable bool
}

// HeldSupportOf says whether a held backup can be restored and whether it has a file to download.
func HeldSupportOf(backup storage.RetainedServiceBackup) HeldBackupSupport {
	_, restorable := heldRestoreFormatOf(backup)
	whole := backup.Status == serviceBackupCompleted
	_, _, locationErr := splitBackupLocation(backup.Location)
	return HeldBackupSupport{Restorable: restorable && whole, Downloadable: whole && locationErr == nil}
}

// HeldDownloadRequest asks for a download link of one held backup of an org.
type HeldDownloadRequest struct{ OrgID, BackupID, ActorID, ClientIP string }

// HeldDownloadLink is a short-lived link to the stored file.
type HeldDownloadLink struct {
	URL       string    `json:"url"`
	ExpiresAt time.Time `json:"expiresAt"`
	Filename  string    `json:"filename"`
}

// DownloadLink mints a link on the platform's own address for the backup's object, which a customer who is leaving
// can take their data with. It works for any kind that is one stored object, restorable or not. The store is not asked.
func (r *HeldBackupRestorer) DownloadLink(ctx context.Context, req HeldDownloadRequest) (*HeldDownloadLink, error) {
	backup, err := r.backups.GetRetainedServiceBackup(ctx, req.OrgID, req.BackupID)
	if err != nil {
		return nil, err
	}
	_, key, err := r.downloadableObject(*backup)
	if err != nil {
		return nil, err
	}
	signer, _, err := r.linkSigner()
	if err != nil {
		return nil, err
	}
	url, expires := signer.HeldBackupLink(req.OrgID, backup.ID, HeldDownloadLinkTTL)
	r.record(ctx, req.ActorID, req.ClientIP, auditHeldBackupDownload, backup.ID, map[string]any{auditKeyProject: backup.ContainerID, "kind": backup.Kind})
	return &HeldDownloadLink{URL: url, ExpiresAt: expires.UTC(), Filename: heldDownloadName(*backup, key)}, nil
}

// HeldServeRequest is what a download link carries to the route that serves it.
type HeldServeRequest struct{ OrgID, BackupID, Exp, Sig, ClientIP string }

// HeldDownloadTarget is the object a verified link may read now.
type HeldDownloadTarget struct {
	OrgID, BackupID, ProjectID, Filename string
	// Stat is what the object is (no body).
	Stat *storagesvc.StreamedObject
	// Open reads it; rangeHeader is the reader's Range value or "".
	Open func(ctx context.Context, rangeHeader string) (*storagesvc.StreamedObject, error)
}

// AuthorizeDownload checks a link and reads the record again, so a backup purged since the link was minted is not
// served. Every refusal is ErrHeldLinkNotFound; a read that failed is its own error, never a refusal.
func (r *HeldBackupRestorer) AuthorizeDownload(ctx context.Context, req HeldServeRequest) (*HeldDownloadTarget, error) {
	signer, creds, err := r.linkSigner()
	if err != nil {
		return nil, err
	}
	if signer.VerifyHeldBackup(req.OrgID, req.BackupID, req.Exp, req.Sig) != nil {
		return nil, ErrHeldLinkNotFound
	}
	backup, err := r.backups.GetRetainedServiceBackup(ctx, req.OrgID, req.BackupID)
	if errors.Is(err, storage.ErrRetainedBackupNotFound) {
		return nil, ErrHeldLinkNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read held backup %s: %w", req.BackupID, err)
	}
	bucket, key, err := r.downloadableObject(*backup)
	if err != nil {
		return nil, ErrHeldLinkNotFound
	}
	store, err := r.openStore(ctx, creds)
	if err != nil {
		return nil, err
	}
	stat, err := store.Head(ctx, bucket, key)
	if errors.Is(err, storagesvc.ErrObjectNotFound) {
		return nil, ErrHeldLinkNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read the object of held backup %s: %w", backup.ID, err)
	}
	return &HeldDownloadTarget{OrgID: req.OrgID, BackupID: backup.ID, ProjectID: backup.ContainerID, Filename: heldDownloadName(*backup, key), Stat: stat,
		Open: func(ctx context.Context, rangeHeader string) (*storagesvc.StreamedObject, error) {
			return store.Get(ctx, bucket, key, rangeHeader)
		}}, nil
}

// RecordDownloadStart audits a transfer that begins. A link is its own credential, so there is no actor.
func (r *HeldBackupRestorer) RecordDownloadStart(ctx context.Context, target *HeldDownloadTarget, clientIP, rangeHeader string) {
	details := map[string]any{"orgId": target.OrgID, auditKeyProject: target.ProjectID}
	if rangeHeader != "" {
		details["range"] = rangeHeader
	}
	r.record(ctx, "", clientIP, auditHeldDownloadStart, target.BackupID, details)
}

// downloadableObject is the object a download of the record reads, when it has one.
func (r *HeldBackupRestorer) downloadableObject(backup storage.RetainedServiceBackup) (bucket, key string, err error) {
	if backup.Status != serviceBackupCompleted {
		return "", "", ErrHeldBackupNotCompleted
	}
	if !HeldSupportOf(backup).Downloadable {
		return "", "", ErrHeldNotDownloadable
	}
	return r.objectOf(backup)
}

// linkSigner signs under a key derived from the backup store's secret, which every replica holds: rotating the
// store's credentials voids the links already out. It does not come from the file store, which may be off.
func (r *HeldBackupRestorer) linkSigner() (*storagesvc.LinkSigner, *domain.S3Credentials, error) {
	creds, ok := r.storage.BackupStorage()
	if !ok || creds == nil {
		return nil, nil, ErrBackupStorageNotConfigured
	}
	mac := hmac.New(sha256.New, []byte(creds.SecretAccessKey))
	mac.Write([]byte(heldLinkKeyDomain))
	signer, err := storagesvc.NewLinkSigner(r.linkOrigin, mac.Sum(nil))
	if err != nil {
		return nil, nil, fmt.Errorf("held backup links: %w", err)
	}
	return signer, creds, nil
}

func (r *HeldBackupRestorer) openStore(ctx context.Context, creds *domain.S3Credentials) (HeldObjectStore, error) {
	if r.open == nil {
		return nil, ErrHeldRestoreNotConfigured
	}
	store, err := r.open(ctx, creds)
	if err != nil {
		return nil, fmt.Errorf(openStoreFormat, err)
	}
	return store, nil
}

// heldDownloadName is <project name>-<backup id><extension of the stored object>, with nothing in it a header could misread.
func heldDownloadName(backup storage.RetainedServiceBackup, key string) string {
	base := path.Base(key)
	extension := base[strings.Index(base+".", "."):]
	extension = strings.TrimSuffix(extension, ".")
	return safeFilePart(backup.ContainerName) + "-" + safeFilePart(backup.ID) + extension
}

func safeFilePart(value string) string {
	var out strings.Builder
	for _, c := range value {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_':
			out.WriteRune(c)
		default:
			out.WriteByte('-')
		}
	}
	if out.Len() == 0 {
		return defaultFilePart
	}
	return out.String()
}
