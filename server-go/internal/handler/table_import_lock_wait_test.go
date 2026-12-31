package handler

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// busyThenFree is a lease pool with no free connection for its first answers.
type busyThenFree struct{ busy int }

func (b *busyThenFree) Acquire(context.Context) (storage.LeaderLease, bool, error) {
	if b.busy > 0 {
		b.busy--
		return nil, false, fmt.Errorf("%w: acquire conn", storage.ErrPoolBusy)
	}
	return b, true, nil
}
func (b *busyThenFree) Release(context.Context) error { return nil }
func (b *busyThenFree) Valid(context.Context) bool    { return true }

func TestAnImportWaitsForAFreeLeaseConnection(t *testing.T) {
	lock := &busyThenFree{busy: 3}
	h := &TableImportHandler{}
	h.SetProjectLock(func(int64) storage.LeaderLock { return lock })
	rec := httptest.NewRecorder()
	release := h.lockAcrossReplicas(rec, httptest.NewRequest(http.MethodPost, "/", nil), "p")
	if release == nil {
		t.Fatalf("refused with %d while the pool was only full", rec.Code)
	}
	release()
}

// The caller leaves while the pool stays full: the wait ends and the import is not started.
func TestAnImportWhosePoolStaysFullEndsWithItsCaller(t *testing.T) {
	h := &TableImportHandler{}
	h.SetProjectLock(func(int64) storage.LeaderLock { return &busyThenFree{busy: 1 << 30} })
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	rec := httptest.NewRecorder()
	release := h.lockAcrossReplicas(rec, httptest.NewRequest(http.MethodPost, "/", nil).WithContext(ctx), "p")
	if release != nil || rec.Code != http.StatusServiceUnavailable {
		t.Errorf("answered %d", rec.Code)
	}
}
