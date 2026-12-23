package handler

import (
	"context"
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storagesvc"
	tusd "github.com/tus/tusd/v2/pkg/handler"
)

// An upload that holds every byte is not yet a file: the parts still have to be
// joined and the object recorded, and either can fail. tusd alone would then
// answer HEAD and PATCH as complete, so the client would believe a file is
// saved that is not there (EXC-1076). Before tusd answers, the upload is
// settled: finished if it can be, refused if it never will be.

const (
	errTusUnusable = "this upload cannot be completed; start the upload again"
	// tusSettleLockWait bounds the wait for a request still working on the upload.
	tusSettleLockWait = 20 * time.Second
)

var errTusGone = tusd.NewError("ERR_TUS_UNUSABLE", errTusUnusable, http.StatusGone)

func (h *StorageHandler) settleTus(ctx context.Context, id string) error {
	if h.tusStore.UsesLocker {
		lock, err := h.tusStore.Locker.NewLock(id)
		if err != nil {
			return tusError(err)
		}
		lockCtx, cancel := context.WithTimeout(ctx, tusSettleLockWait)
		defer cancel()
		// As for tusd's own requests, a resuming client may interrupt its stalled one on this replica.
		// This lock is held briefly and ignores such a request itself.
		if err := lock.Lock(lockCtx, func() {
			// A request to release is not honoured: the lock is let go when this returns.
		}); err != nil {
			return tusd.ErrLockTimeout
		}
		defer func() {
			if err := lock.Unlock(); err != nil {
				log.Printf("storage resumable upload: unlock: %v", err)
			}
		}()
	}
	upload, err := h.tusStore.Core.GetUpload(ctx, id)
	if err != nil {
		return tusError(err)
	}
	progress, info, err := storagesvc.ResumableProgress(ctx, upload)
	switch {
	case errors.Is(err, tusd.ErrNotFound):
		return tusd.ErrNotFound
	case err != nil:
		return tusError(err)
	case progress == storagesvc.UploadUnjoinable:
		h.endTus(ctx, upload)
		return errTusGone
	case progress != storagesvc.UploadHeld:
		return nil
	}
	if err := upload.FinishUpload(ctx); err != nil {
		// Already joined by an attempt whose answer was lost: go on and record.
		var missing interface{ ErrorCode() string }
		if !errors.As(err, &missing) || missing.ErrorCode() != "NoSuchUpload" {
			return tusError(err)
		}
	}
	_, err = h.recordTusUpload(tusd.HookEvent{Context: ctx, Upload: info})
	return err
}

// tusConfirmRefusal is what a failed confirmation answers. A refusal that will
// not change ends the upload, so it never reads as complete; anything else
// leaves it for the next request to finish.
func (h *StorageHandler) tusConfirmRefusal(ctx context.Context, id string, cause error) error {
	var invalid *storagesvc.ValidationError
	gone := errors.Is(cause, storagesvc.ErrObjectNotFound)
	if !gone && !errors.As(cause, &invalid) {
		return tusError(cause)
	}
	upload, err := h.tusStore.Core.GetUpload(ctx, id)
	if err != nil {
		return tusError(err)
	}
	h.endTus(ctx, upload)
	if gone {
		return errTusGone
	}
	return tusError(cause)
}

// endTus drops an upload that can never complete, and its parts. A failure
// leaves it to the reaper.
func (h *StorageHandler) endTus(ctx context.Context, upload tusd.Upload) {
	if err := h.tusStore.Terminater.AsTerminatableUpload(upload).Terminate(context.WithoutCancel(ctx)); err != nil {
		log.Printf("storage resumable upload: end unusable upload: %v", err)
	}
}

// noteTusRecorded notes in the upload's state that its file is saved.
func (h *StorageHandler) noteTusRecorded(id string) func(context.Context) error {
	return func(ctx context.Context) error {
		if h.tusStore == nil || id == "" {
			return nil
		}
		upload, err := h.tusStore.Core.GetUpload(ctx, id)
		if err != nil {
			return err
		}
		err = storagesvc.MarkResumableRecorded(context.WithoutCancel(ctx), upload)
		if errors.Is(err, tusd.ErrNotFound) {
			return nil // no state left to note it in
		}
		return err
	}
}

func writeTusRefusal(w http.ResponseWriter, err error) {
	var refusal tusd.Error
	if !errors.As(err, &refusal) {
		refusal = tusd.NewError(tusUploadErrCode, errStorageFailed, http.StatusInternalServerError)
	}
	w.Header().Set("Tus-Resumable", "1.0.0")
	w.Header().Set(cacheControlHeader, cacheNoStore)
	w.Header().Set(hdrContentType, "text/plain; charset=utf-8")
	w.WriteHeader(refusal.HTTPResponse.StatusCode)
	if _, err := w.Write([]byte(refusal.HTTPResponse.Body)); err != nil {
		log.Printf("storage resumable upload: write refusal: %v", err)
	}
}
