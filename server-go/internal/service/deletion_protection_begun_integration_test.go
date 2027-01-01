//go:build integration

package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

// beforeTheRecord is the platform's store that runs do once, just before a write of the named kind.
type beforeTheRecord struct {
	*postgres.Store
	request, claim func()
}

func runOnce(do *func()) {
	if run := *do; run != nil {
		*do = nil
		run()
	}
}

func (s *beforeTheRecord) RecordDeletionRequest(row *domain.DatabaseInstance) error {
	runOnce(&s.request)
	return s.Store.RecordDeletionRequest(row)
}

func (s *beforeTheRecord) BeginDeletion(projectID string, deleteBackups *bool) (bool, error) {
	runOnce(&s.claim)
	return s.Store.BeginDeletion(projectID, deleteBackups)
}

// The owner's own click lands after the delete looked and before it wrote, for both kinds of delete.
func TestProtectionTurnedOnDuringADeleteIsKeptOnARealStore(t *testing.T) {
	for name, c := range map[string]struct {
		place func(*beforeTheRecord, func())
		del   func(*deleteNowWorld) error
	}{
		"delete now": {func(s *beforeTheRecord, do func()) { s.claim = do }, func(w *deleteNowWorld) error {
			return w.svc.DeleteNow(context.Background(), w.project, DeprovisionOptions{})
		}},
		"delete in 7 days": {func(s *beforeTheRecord, do func()) { s.request = do }, func(w *deleteNowWorld) error {
			_, err := w.svc.ScheduleDeletion(context.Background(), w.project, DeprovisionOptions{})
			return err
		}},
	} {
		t.Run(name, func(t *testing.T) {
			w := newDeleteNowWorld(t)
			unprotect(t, w.pg, w.project)
			pauser := &stoppingPauser{store: w.pg}
			w.svc.SetDeletionPauser(pauser)
			store := &beforeTheRecord{Store: w.pg}
			w.svc.store = store
			c.place(store, func() {
				row, on := readRow(t, w), true
				row.DeletionProtection = &on
				if err := w.pg.UpdateIfStatus(row, row.Status); err != nil {
					t.Error(err)
				}
			})

			err := c.del(w)
			row := readRow(t, w)
			if !errors.Is(err, ErrDeletionProtected) || row.Status != rowActive || !isProtected(row) {
				t.Fatalf("%v, row %s, protected %t; want it refused, running and protected", err, row.Status, isProtected(row))
			}
			if len(pauser.calls) != 0 || len(w.bucket.remaining()) != 1 {
				t.Fatalf("stops %v, backups %v; a refused delete changes nothing", pauser.calls, w.bucket.remaining())
			}
		})
	}
}

func readRow(t *testing.T, w *deleteNowWorld) *domain.DatabaseInstance {
	t.Helper()
	row, err := w.pg.FindByProjectID(w.project)
	if err != nil || row == nil {
		t.Fatalf("the project is gone: %v", err)
	}
	return row
}
