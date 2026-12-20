package handler

import (
	"errors"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// unsettledOr answers 409 for a project another operation holds or whose
// status moved under this one: the same call converges once it settles.
func unsettledOr(err error, fallback int) int {
	if errors.Is(err, storage.ErrProjectBusy) || errors.Is(err, storage.ErrProjectStatusChanged) ||
		errors.Is(err, service.ErrProjectNotActive) || errors.Is(err, service.ErrCopiesNotReady) || isReplicaRefusal(err) {
		return http.StatusConflict
	}
	return fallback
}

// unavailableOr answers 503 for a database the platform could not reach (retry later), else fallback.
func unavailableOr(err error, fallback int) int {
	if errors.Is(err, service.ErrDatabaseUnavailable) || errors.Is(err, provisioner.ErrStatementUnconfirmed) ||
		errors.Is(err, provisioner.ErrPrimaryNotAnswering) {
		return http.StatusServiceUnavailable
	}
	return fallback
}
