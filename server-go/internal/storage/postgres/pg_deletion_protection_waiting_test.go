//go:build integration

package postgres

import (
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// waitsForTheRow runs write while another transaction holds the project's row with what changed it, and lets that one
// commit only once the write waits for it: the write began before the change could be seen.
func waitsForTheRow(t *testing.T, store *Store, write func() error, change string, args ...any) error {
	t.Helper()
	tx, err := store.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback() //nolint:errcheck // rollback after a commit is a no-op
	if _, err := tx.Exec(change, args...); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- write() }()
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		var waiting int
		if err := store.db.QueryRow(`SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting > 0 {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the write never waited for the row")
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return <-done
}

// The two clicks meet on the row itself, in both orders, for a customer whose use is metered and for one whose is not:
// whoever waited for the row sees what the other wrote, and is refused.
func TestAProtectionAndADeleteThatMeetOnTheRow(t *testing.T) {
	for name, rig := range map[string]func(*testing.T) (*Store, string){
		"metered":     func(t *testing.T) (*Store, string) { r := newStepRig(t, "meet"); return r.store, r.org },
		"not metered": func(t *testing.T) (*Store, string) { return testStore(t), "org-protect" },
	} {
		t.Run(name, func(t *testing.T) {
			store, org := rig(t)
			for kind, write := range deletionWrites(store) {
				t.Run(kind, func(t *testing.T) { deleteWaitsForProtection(t, store, org, write) })
			}
			for _, status := range []domain.ProvisioningStage{domain.StatusPausing, domain.StatusPendingDeletion, domain.StatusDeleting} {
				t.Run("protecting one that is "+string(status), func(t *testing.T) { protectionWaitsForDelete(t, store, org, status) })
			}
		})
	}
}

func deleteWaitsForProtection(t *testing.T, store *Store, org string, write func(*domain.DatabaseInstance) error) {
	looked := lookedAtIn(t, store, org)
	err := waitsForTheRow(t, store, func() error { return write(looked) },
		`UPDATE database_instances SET deletion_protection = true WHERE project_id = $1`, looked.ProjectID)
	row := rowNow(t, store, looked.ProjectID)
	if !errors.Is(err, storage.ErrDeletionProtected) || row.Status != string(domain.StatusActive) || !isOn(row) {
		t.Fatalf("delete: %v, row %s, protected %t; want it refused, running and protected", err, row.Status, isOn(row))
	}
}

func protectionWaitsForDelete(t *testing.T, store *Store, org string, status domain.ProvisioningStage) {
	looked := lookedAtIn(t, store, org)
	err := waitsForTheRow(t, store, func() error { return store.WriteDeletionProtection(looked.ProjectID, true, looked.Status) },
		`UPDATE database_instances SET status = $2, pause_reason = $3 WHERE project_id = $1`, looked.ProjectID, string(status), pauseReasonDeletion)
	refused := errors.Is(err, storage.ErrProjectStatusChanged) || errors.Is(err, storage.ErrProjectDeleting)
	if row := rowNow(t, store, looked.ProjectID); !refused || row.Status != string(status) || isOn(row) {
		t.Fatalf("protect: %v, row %s, protected %t; want it refused and not protected", err, row.Status, isOn(row))
	}
}

// lookedAtIn makes an unprotected project of the org and gives its row as both clicks read it.
func lookedAtIn(t *testing.T, store *Store, org string) *domain.DatabaseInstance {
	t.Helper()
	id := "proj-meet-" + time.Now().Format("150405.000000000")
	if err := store.Create(instanceRow(id, org)); err != nil {
		t.Fatal(err)
	}
	return rowNow(t, store, id)
}
