package service

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// HeldDownloadLinkTTL is how long a download link works: long enough to start a large download, short enough that a
// link that leaks is soon dead.
const HeldDownloadLinkTTL = 15 * time.Minute

const (
	auditHeldBackupDownload = "held_backup.download"
	defaultFilePart         = "backup"
)

// ErrHeldNotDownloadable is a held backup that is not one stored object (held files are many).
var ErrHeldNotDownloadable = errors.New("this held backup is not a single file, so it has no download")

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

// DownloadLink signs a read link for the backup's object, which a customer who is leaving can take their data with.
// It works for any kind that is one stored object, restorable or not.
func (r *HeldBackupRestorer) DownloadLink(ctx context.Context, req HeldDownloadRequest) (*HeldDownloadLink, error) {
	backup, err := r.backups.GetRetainedServiceBackup(ctx, req.OrgID, req.BackupID)
	if err != nil {
		return nil, err
	}
	if backup.Status != serviceBackupCompleted {
		return nil, ErrHeldBackupNotCompleted
	}
	if !HeldSupportOf(*backup).Downloadable {
		return nil, ErrHeldNotDownloadable
	}
	bucket, key, err := r.objectOf(*backup)
	if err != nil {
		return nil, err
	}
	creds, _ := r.storage.BackupStorage()
	if r.open == nil {
		return nil, ErrHeldRestoreNotConfigured
	}
	store, err := r.open(ctx, creds)
	if err != nil {
		return nil, fmt.Errorf(openStoreFormat, err)
	}
	filename := heldDownloadName(*backup, key)
	url, err := store.PresignGet(ctx, bucket, key, filename, HeldDownloadLinkTTL)
	if err != nil {
		return nil, fmt.Errorf("sign the held backup download: %w", err)
	}
	r.record(ctx, req.ActorID, req.ClientIP, auditHeldBackupDownload, backup.ID, map[string]any{auditKeyProject: backup.ContainerID, "kind": backup.Kind})
	return &HeldDownloadLink{URL: url, ExpiresAt: r.now().Add(HeldDownloadLinkTTL), Filename: filename}, nil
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
