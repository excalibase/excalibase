package main

import (
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// newRetainedBackupsHandler lists an org's held service backups; nil when the store keeps none.
func newRetainedBackupsHandler(sqlStore storage.PlatformStore) *handler.RetainedBackupsHandler {
	source, ok := sqlStore.(storage.RetainedServiceBackupReader)
	if !ok {
		return nil
	}
	return handler.NewRetainedBackupsHandler(source, sqlStore)
}

// mountRetainedBackups adds the read-only held-backups list to the org routes, while project containers are on:
// only a container delete holds backups.
func mountRetainedBackups(d *handlerDeps) {
	if d.retainedBackups != nil && d.orgHandler != nil {
		d.orgHandler.SetRetainedBackups(d.retainedBackups, features.Require(d.features, features.ProjectContainers))
	}
}
