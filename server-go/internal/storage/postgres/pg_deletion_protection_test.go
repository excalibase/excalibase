//go:build integration

package postgres

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// protect turns the protection on as the owner's click does: the row is read, then written while it is in that status.
func protect(store *Store, projectID string) error {
	row, err := store.FindByProjectID(projectID)
	if err != nil {
		return err
	}
	return store.WriteDeletionProtection(row.ProjectID, true, row.Status)
}

// deletionWrites are the writes a deletion begins with, each given the row as it was read before.
func deletionWrites(store *Store) map[string]func(*domain.DatabaseInstance) error {
	return map[string]func(*domain.DatabaseInstance) error{
		"delete now": func(row *domain.DatabaseInstance) error {
			_, err := store.BeginDeletion(row.ProjectID, nil)
			return err
		},
		"delete in one status": func(row *domain.DatabaseInstance) error {
			_, err := store.BeginDeletionIfStatus(row.ProjectID, nil, row.Status)
			return err
		},
		"the request": func(row *domain.DatabaseInstance) error {
			at := time.Now()
			row.DeletionScheduledAt = &at
			return store.RecordDeletionRequest(row)
		},
		"the stop": func(row *domain.DatabaseInstance) error {
			from, at := row.Status, time.Now()
			row.Status, row.PauseReason, row.DeletionScheduledAt = string(domain.StatusPausing), pauseReasonDeletion, &at
			return store.UpdateIfStatus(row, from)
		},
		"the schedule": func(row *domain.DatabaseInstance) error {
			from, at := row.Status, time.Now()
			row.Status, row.DeletionScheduledAt, row.DeletionDueAt = string(domain.StatusPendingDeletion), &at, &at
			return store.UpdateIfStatus(row, from)
		},
	}
}

func isOn(row *domain.DatabaseInstance) bool {
	return row.DeletionProtection != nil && *row.DeletionProtection
}

// lookedAt makes an unprotected project and gives its row as a delete would read it.
func lookedAt(t *testing.T, store *Store, projectID string) *domain.DatabaseInstance {
	t.Helper()
	if err := store.Create(instanceRow(projectID, "org-protect")); err != nil {
		t.Fatal(err)
	}
	return rowNow(t, store, projectID)
}

func rowNow(t *testing.T, store *Store, projectID string) *domain.DatabaseInstance {
	t.Helper()
	row, err := store.FindByProjectID(projectID)
	if err != nil || row == nil {
		t.Fatalf("read %s: %v", projectID, err)
	}
	return row
}

func TestProtectionTurnedOnBetweenTheLookAndTheWriteIsKept(t *testing.T) {
	store := testStore(t)
	n := 0
	for name, write := range deletionWrites(store) {
		n++
		id := fmt.Sprintf("proj-protect%02d", n)
		t.Run(name, func(t *testing.T) {
			looked := lookedAt(t, store, id)
			if err := protect(store, id); err != nil {
				t.Fatal(err)
			}

			err := write(looked)
			row := rowNow(t, store, id)
			if !errors.Is(err, storage.ErrDeletionProtected) || row.Status != string(domain.StatusActive) || !isOn(row) || row.DeletionScheduledAt != nil {
				t.Fatalf("%v, row %s, protected %t, asked for at %v; want it refused and the project as it was",
					err, row.Status, isOn(row), row.DeletionScheduledAt)
			}
		})
	}
}

// Both clicks at once, many times: one of them wins and the other is refused, never both and never neither.
func TestProtectionAndDeletionAtOnceOneWins(t *testing.T) {
	store := testStore(t)
	writes := deletionWrites(store)
	delete(writes, "the request") // it alone begins nothing, and the stop after it is refused
	for name, write := range writes {
		t.Run(name, func(t *testing.T) {
			kept := 0
			const rounds = 40
			for round := range rounds {
				if protectionWins(t, store, fmt.Sprintf("proj-once-%d-%d", len(name), round), write) {
					kept++
				}
			}
			t.Logf("protected %d times, deleted %d times", kept, rounds-kept)
		})
	}
}

// protectionWins lets both clicks go at once and says whether the protection won; it fails when both did or neither.
func protectionWins(t *testing.T, store *Store, id string, write func(*domain.DatabaseInstance) error) bool {
	t.Helper()
	looked := lookedAt(t, store, id)
	var deleteErr, protectErr error
	var clicks sync.WaitGroup
	start := make(chan struct{})
	clicks.Go(func() { <-start; deleteErr = write(looked) })
	clicks.Go(func() { <-start; protectErr = protect(store, id) })
	close(start)
	clicks.Wait()

	row := rowNow(t, store, id)
	kept := row.Status == string(domain.StatusActive)
	if (protectErr == nil) != kept || (deleteErr == nil) == kept || isOn(row) != kept {
		t.Fatalf("%s: delete %v, protect %v, row %s, protected %t", id, deleteErr, protectErr, row.Status, isOn(row))
	}
	return kept
}

// What was removed does not come back, so a deletion that began goes on whatever the row says by then.
func TestADeletionThatBeganGoesOnThoughTheRowSaysProtected(t *testing.T) {
	store := testStore(t)
	inst := instanceRow("proj-protect90", "org-protect")
	if err := store.Create(inst); err != nil {
		t.Fatal(err)
	}
	if _, err := store.BeginDeletion(inst.ProjectID, nil); err != nil {
		t.Fatal(err)
	}
	if err := protect(store, inst.ProjectID); !errors.Is(err, storage.ErrProjectDeleting) {
		t.Fatalf("protecting a project being deleted: %v, want ErrProjectDeleting", err)
	}
	if _, err := store.DB().Exec(`UPDATE database_instances SET deletion_protection = true WHERE project_id = $1`, inst.ProjectID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.BeginDeletion(inst.ProjectID, nil); err != nil {
		t.Fatalf("the deletion does not go on: %v", err)
	}
}

// The request is written alone: what changed on the row since it was read stays.
func TestTheDeletionRequestChangesNothingElse(t *testing.T) {
	store := testStore(t)
	inst := instanceRow("proj-protect91", "org-protect")
	if err := store.Create(inst); err != nil {
		t.Fatal(err)
	}
	looked, err := store.FindByProjectID(inst.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().Exec(`UPDATE database_instances SET webhook_url = 'https://new.example' WHERE project_id = $1`, inst.ProjectID); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Truncate(time.Microsecond)
	looked.DeletionScheduledAt, looked.DeletionDeleteBackups = &at, true
	if err := store.RecordDeletionRequest(looked); err != nil {
		t.Fatal(err)
	}
	row, err := store.FindByProjectID(inst.ProjectID)
	if err != nil || row.DeletionScheduledAt == nil || !row.DeletionScheduledAt.Equal(at) || !row.DeletionDeleteBackups || row.WebhookURL != "https://new.example" {
		t.Fatalf("row %+v %v", row, err)
	}

	looked.Status = string(domain.StatusPaused)
	if err := store.RecordDeletionRequest(looked); !errors.Is(err, storage.ErrProjectStatusChanged) {
		t.Fatalf("a project that moved since: %v, want ErrProjectStatusChanged", err)
	}
}

// A delete the protection refuses leaves the customer's bill as it was: the database runs on. The delete that goes
// through ends the bill in its own write.
func TestADeleteRefusedByItsProtectionLeavesTheBillRunning(t *testing.T) {
	r := newStepRig(t, "kept")
	if err := protect(r.store, r.project); err != nil {
		t.Fatal(err)
	}
	for name, write := range deletionWrites(r.store) {
		if err := write(rowNow(t, r.store, r.project)); !errors.Is(err, storage.ErrDeletionProtected) {
			t.Fatalf("%s: %v, want it refused", name, err)
		}
		if r.ended() || r.status() != string(domain.StatusActive) {
			t.Fatalf("%s: status %s, bill ended %t; want both as they were", name, r.status(), r.ended())
		}
	}
	if err := r.store.WriteDeletionProtection(r.project, false, string(domain.StatusActive)); err != nil {
		t.Fatal(err)
	}
	if r.ended() {
		t.Fatal("switching the protection off ended the bill")
	}
	if _, err := r.store.BeginDeletion(r.project, nil); err != nil {
		t.Fatal(err)
	}
	if !r.ended() {
		t.Fatal("the database is being deleted and the bill runs on")
	}
}

// Once a deletion is recorded the protection cannot be turned on, whoever asks and whatever was read: the deletion's
// next write would take it off again. It can be turned off, and turned on again after the deletion was taken back.
func TestTheProtectionIsNotTurnedOnOverARecordedDeletion(t *testing.T) {
	store := testStore(t)
	for _, status := range []domain.ProvisioningStage{domain.StatusPausing, domain.StatusPaused, domain.StatusPendingDeletion} {
		t.Run(string(status), func(t *testing.T) { recordedThenTakenBack(t, store, status) })
	}
}

func recordedThenTakenBack(t *testing.T, store *Store, status domain.ProvisioningStage) {
	t.Helper()
	row := lookedAt(t, store, "proj-recorded-"+strings.ToLower(strings.ReplaceAll(string(status), "_", "-")))
	at := time.Now()
	row.Status, row.PauseReason, row.DeletionScheduledAt = string(status), pauseReasonDeletion, &at
	if err := store.Update(row); err != nil {
		t.Fatal(err)
	}
	if err := protect(store, row.ProjectID); !errors.Is(err, storage.ErrProjectStatusChanged) || isOn(rowNow(t, store, row.ProjectID)) {
		t.Fatalf("turned on: %v, protected %t; want it refused", err, isOn(rowNow(t, store, row.ProjectID)))
	}
	if err := store.WriteDeletionProtection(row.ProjectID, false, string(status)); err != nil {
		t.Fatalf("turned off: %v", err)
	}
	row.Status, row.DeletionScheduledAt = string(domain.StatusPaused), nil
	if err := store.Update(row); err != nil {
		t.Fatal(err)
	}
	if err := protect(store, row.ProjectID); err != nil || !isOn(rowNow(t, store, row.ProjectID)) {
		t.Fatalf("turned on after it was taken back: %v", err)
	}
}
