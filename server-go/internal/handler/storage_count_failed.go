package handler

import (
	"errors"
	"log"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storagebudget"
)

// writeIfCountFailed answers a storage count that did not work out (EXC-1198); httpError makes it 503 with
// Retry-After, also where a writer passes the error's text itself. It reports whether it wrote.
func writeIfCountFailed(w http.ResponseWriter, err error) bool {
	if !errors.Is(err, storagebudget.ErrCountFailed) {
		return false
	}
	httpError(w, storagebudget.ErrCountFailed.Error(), http.StatusServiceUnavailable)
	return true
}

// writeDiskBudgetRefusal answers an app disk the storage budget did not admit.
func writeDiskBudgetRefusal(w http.ResponseWriter, err error) {
	if errors.Is(err, storagebudget.ErrExceeded) {
		httpError(w, storagebudget.ErrExceeded.Error(), http.StatusConflict)
		return
	}
	if writeIfPoolBusy(w, err) {
		return
	}
	log.Printf("app disk: storage budget: %v", err)
	httpError(w, domain.MsgTryAgain, http.StatusInternalServerError)
}
