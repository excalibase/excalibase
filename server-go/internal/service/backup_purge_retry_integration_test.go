//go:build integration

package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// On a real platform database: the purge keeps the record while a step refuses, and removes it last.
func TestThePurgeRemovesTheRecordLastFromARealStore(t *testing.T) {
	ctx := context.Background()
	ways := map[string]func(*deleteNowWorld) error{
		"by hand": func(w *deleteNowWorld) error {
			_, err := w.svc.PurgeBackups(ctx, w.project)
			return err
		},
		byTheTimer: func(w *deleteNowWorld) error {
			if len(w.svc.RetryFailedRollbacks(ctx)) == 0 {
				return errNotFinished
			}
			return nil
		},
	}
	for way, purge := range ways {
		t.Run(way, func(t *testing.T) { purgeOnARealStore(t, purge) })
	}
}

func purgeOnARealStore(t *testing.T, purge func(*deleteNowWorld) error) {
	w := newDeleteNowWorld(t)
	unprotect(t, w.pg, w.project)
	files := &fakeObjectPurger{err: errors.New("files refused")}
	w.svc.SetObjectPurger(files)
	w.bucket.deleteErr = errors.New("bucket unavailable")
	err := w.svc.DeleteNow(context.Background(), w.project, DeprovisionOptions{})
	w.wantRow(t, err != nil, string(domain.StatusBackupsPendingDelete))

	w.bucket.deleteErr = nil
	w.wantRow(t, purge(w) != nil, string(domain.StatusDeleting))

	files.err = nil
	report := w.svc.RunDueDeletions(context.Background())
	w.wantRow(t, len(report.Deleted) == 1, "GONE")
	left, err := w.svc.vault.List(vaultProjectPrefix(w.project))
	if err != nil || len(left)+len(w.bucket.remaining()) != 0 || len(files.purgedProjects()) != 1 {
		t.Fatalf("passwords %v (%v), files %v, backups %v; want none left", left, err, files.purgedProjects(), w.bucket.remaining())
	}
}

// wantRow checks what the last call answered and what the row reads after it.
func (w *deleteNowWorld) wantRow(t *testing.T, answered bool, want string) {
	t.Helper()
	if got := w.rowStatus(); !answered || got != want {
		t.Fatalf("answered as expected %t, row %s, want %s", answered, got, want)
	}
}
