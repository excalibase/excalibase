package handler

import (
	"errors"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/service"
)

// writeIfNoBackupRoom answers a backup, restore or copy refused because the
// backup it needs has no disk to run on (EXC-1108), and reports whether it did.
// The cause stays in the log: only the refusal's own words are sent.
func writeIfNoBackupRoom(w http.ResponseWriter, err error) bool {
	for refusal, status := range map[error]int{
		service.ErrNoRoomForBackup:        http.StatusConflict,
		service.ErrNoRoomForRestoreBackup: http.StatusConflict,
		service.ErrBackupRoomUnknown:      http.StatusServiceUnavailable,
	} {
		if errors.Is(err, refusal) {
			httpError(w, refusal.Error(), status)
			return true
		}
	}
	return false
}
