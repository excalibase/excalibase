package service

import (
	"errors"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// ErrPortWaitsForRestore refuses opening the public port while the project's database is being restored. It
// can be asked again once the restore has finished.
var ErrPortWaitsForRestore = errors.New("the project's database is being restored; open the public port again when the restore has finished")

// notServableRefusal is why a port cannot be opened for a project in this status: a restore can be waited
// for; a project on its way out is not active.
func notServableRefusal(status string) error {
	switch {
	case status == string(domain.StatusRestoring):
		return ErrPortWaitsForRestore
	case domain.IsNotServable(status):
		return fmt.Errorf("%s; %w", domain.NotServableReason(status), ErrProjectNotActive)
	}
	return nil
}
