package handler

import (
	"errors"
	"log"
	"net/http"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// deletionSentinels are the refusals of a delete whose own words are meant for the caller.
var deletionSentinels = []error{
	service.ErrProjectOperationRunning, service.ErrSourceHasReplicas,
	service.ErrDatabaseHoldsProjectApps, service.ErrDatabaseHoldsApps,
	service.ErrDatabasesChanged, service.ErrBackupPurgeNotConfigured, service.ErrReplicaStoreUnsupported, service.ErrDeletionGraceUnavailable,
}

// Two refusals name an id and a status, and no way on: the caller reads these instead.
const (
	deletionProtectedWords = "deletion protection is on: turn it off first, then delete again"
	deletionChangedWords   = "the project's state changed before the delete began: reload and try again"
)

// refuseDelete answers a refused delete in the caller's words; the full text stays in the log.
func refuseDelete(w http.ResponseWriter, err error, status int) {
	log.Printf("delete refused: %s", safeLog(logDetail(err)))
	httpError(w, deletionWords(err), status)
}

// deletionWords is the caller's sentence for a refused delete. A refusal worded for the customer is that sentence;
// any other starts at the refusal's own words, so what it says after them (which replica, which database) is kept and
// what our steps wrapped around it stays in the log.
func deletionWords(err error) string {
	var worded interface{ CustomerSentence() string }
	if errors.As(err, &worded) {
		return worded.CustomerSentence()
	}
	if errors.Is(err, service.ErrDeletionProtected) {
		return deletionProtectedWords
	}
	if errors.Is(err, storage.ErrProjectStatusChanged) {
		return deletionChangedWords
	}
	for _, sentinel := range deletionSentinels {
		if _, after, found := strings.Cut(err.Error(), sentinel.Error()); found && errors.Is(err, sentinel) {
			return safeError(errors.New(sentinel.Error() + after))
		}
	}
	return lifecycleUnexpected
}
