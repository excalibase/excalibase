package handler

import (
	"maps"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// shownBackup is one backup of a list or a trigger answer as a customer reads it.
func shownBackup(backup map[string]interface{}) map[string]interface{} {
	shown := maps.Clone(backup)
	for key, value := range shown {
		if text, ok := value.(string); ok {
			shown[key] = domain.ShownBackupID(text)
		}
	}
	return shown
}

func shownBackups(backups []map[string]interface{}) []map[string]interface{} {
	shown := make([]map[string]interface{}, len(backups))
	for i, backup := range backups {
		shown[i] = shownBackup(backup)
	}
	return shown
}

// shownSavedCopies names the copies a restore saved as the backup list does.
func shownSavedCopies(copies []domain.SavedCopy) []domain.SavedCopy {
	var shown []domain.SavedCopy
	for _, copied := range copies {
		copied.BackupID = domain.ShownBackupID(copied.BackupID)
		shown = append(shown, copied)
	}
	return shown
}
