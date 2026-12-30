package handler

import (
	"errors"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"log"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storagebudget"
)

// writeIfCountFailed answers a storage count that did not work out, or a budget still held by another (EXC-1198); httpError makes it 503 with
// Retry-After, also where a writer passes the error's text itself. A read that failed is answered here too
// (EXC-1422): every error writer comes through. It reports whether it wrote.
func writeIfCountFailed(w http.ResponseWriter, err error) bool {
	switch {
	case errors.Is(err, storage.ErrReadFailed):
		writeNotJudged(w, err)
	case errors.Is(err, storagebudget.ErrCountFailed):
		httpError(w, storagebudget.ErrCountFailed.Error(), http.StatusServiceUnavailable)
	case errors.Is(err, storagebudget.ErrBudgetBusy):
		httpError(w, storagebudget.ErrBudgetBusy.Error(), http.StatusServiceUnavailable)
	default:
		return false
	}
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
