package service

import (
	"context"
	"errors"
	"fmt"
	"log"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// The held files of a removed database (EXC-944) are one record in the retained table beside its held backup. They stay
// where they are, under projects/<database id>/ in the object store, until the retained purge reaches the record.
const (
	HeldBackupKindFiles = "storage"
	HeldBackupTypeFiles = "bucket_files"
)

// errHeldFilesNoDatabase is a files record that names no database: purging "nothing" must never become a purge of everything.
var errHeldFilesNoDatabase = errors.New("a held files record names no database")

// projectFilesHolder keeps a removed database's files instead of purging them, and says whether it did.
type projectFilesHolder interface {
	Hold(ctx context.Context, inst *domain.DatabaseInstance) (bool, error)
}

// SetHeldFiles adds the keep-the-files decision to a removal whose backups are kept (EXC-944).
func (s *ProvisioningService) SetHeldFiles(holder projectFilesHolder) { s.heldFiles = holder }

// HeldProjectFiles records the stored files of a database being removed as held. Behind the held backup flag.
type HeldProjectFiles struct {
	records storage.HeldFilesWriter
	homes   databaseHomes
	flags   features.Flags
}

func NewHeldProjectFiles(records storage.HeldFilesWriter, homes databaseHomes, flags features.Flags) *HeldProjectFiles {
	return &HeldProjectFiles{records: records, homes: homes, flags: flags}
}

// Hold says whether the files are now held; false means nothing was recorded and the caller purges as it always did.
// A record that cannot be written is an error, never a fallback to the purge: the removal retries, the files stay.
func (h *HeldProjectFiles) Hold(ctx context.Context, inst *domain.DatabaseInstance) (bool, error) {
	if !features.Enabled(ctx, h.flags, features.HeldBackupWriter) {
		return false, nil
	}
	container, err := h.homes.ProjectForDatabase(ctx, inst.ProjectID)
	if errors.Is(err, storage.ErrContainerNotFound) || (err == nil && container == nil) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("find the container of %s: %w", inst.ProjectID, err)
	}
	id, err := newHeldBackupID()
	if err != nil {
		return false, err
	}
	err = h.records.HoldServiceFiles(ctx, storage.HeldServiceBackupStart{ID: id, ContainerID: container.ID, ServiceID: inst.ProjectID,
		Kind: HeldBackupKindFiles, Type: HeldBackupTypeFiles})
	if errors.Is(err, storage.ErrHeldBackupServiceGone) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("hold the files of %s: %w", inst.ProjectID, err)
	}
	return true, nil
}

// HeldFilesRemover sends a due files record to the purge of the database's prefix and every other record to the backup remover.
type HeldFilesRemover struct {
	files ProjectObjectPurger
	next  ServiceBackupObjectRemover
}

func NewHeldFilesRemover(files ProjectObjectPurger, next ServiceBackupObjectRemover) *HeldFilesRemover {
	return &HeldFilesRemover{files: files, next: next}
}

func (r *HeldFilesRemover) RemoveObject(ctx context.Context, backup storage.RetainedServiceBackup) error {
	if backup.Kind != HeldBackupKindFiles {
		return r.next.RemoveObject(ctx, backup)
	}
	if backup.ServiceID == "" {
		return errHeldFilesNoDatabase
	}
	deleted, err := r.files.PurgeProjectObjects(ctx, backup.ServiceID)
	if err != nil {
		return fmt.Errorf("purge the held files of %s: %w", backup.ServiceID, err)
	}
	log.Printf("held files purge for %s deleted %d objects", backup.ServiceID, deleted)
	return nil
}

// keepOrPurgeProjectObjects is the files step of a removal. When its backups are kept and the files are held for the
// same period (EXC-944), the purge is left to the retained purge; otherwise the files go now, as they always did.
func (s *ProvisioningService) keepOrPurgeProjectObjects(deleteBackups bool) func(context.Context, *domain.DatabaseInstance) error {
	if deleteBackups || s.heldFiles == nil {
		return s.purgeProjectObjects
	}
	return func(ctx context.Context, inst *domain.DatabaseInstance) error {
		held, err := s.heldFiles.Hold(ctx, inst)
		if err != nil {
			return err
		}
		if held {
			log.Printf("object purge for %s deferred: its files are held with its backups", inst.ProjectID)
			return nil
		}
		return s.purgeProjectObjects(ctx, inst)
	}
}
