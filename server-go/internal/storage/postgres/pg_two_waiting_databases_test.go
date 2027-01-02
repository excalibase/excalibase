//go:build integration

package postgres

import (
	"errors"
	"sync"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// bothWaiting is a project whose two databases wait for their deletion; the first is the one apps run beside.
func bothWaiting(t *testing.T, withApp bool) (*Store, *domain.DatabaseInstance, *domain.DatabaseInstance) {
	t.Helper()
	store, first, second, _ := legacyWithSibling(t)
	if withApp {
		fileApp(t, store, first.ProjectID)
	}
	for _, inst := range []*domain.DatabaseInstance{second, first} {
		if err := setStatus(t, store, inst, domain.StatusPendingDeletion); err != nil {
			t.Fatalf("schedule %s: %v", inst.ProjectID, err)
		}
	}
	return store, first, second
}

func statusOf(t *testing.T, store *Store, id string) string {
	t.Helper()
	row, err := store.FindByProjectID(id)
	if err != nil || row == nil {
		t.Fatalf("read %s: %v", id, err)
	}
	return row.Status
}

// wantDeleteHeld asks to delete the first database now and wants a refusal that names the second.
func wantDeleteHeld(t *testing.T, store *Store, first, second *domain.DatabaseInstance, when string) {
	t.Helper()
	if _, err := store.BeginDeletion(first.ProjectID, nil); heldBy(t, err) != second.ProjectID {
		t.Fatalf("%s: got %v, want the delete held", when, err)
	}
}

func TestTheAppsStayWhileTheOtherWaitingDatabaseCanBeTakenBack(t *testing.T) {
	for name, apps := range map[string]int{"with an app": 1, "without an app": 0} {
		t.Run(name, func(t *testing.T) {
			store, first, second := bothWaiting(t, apps == 1)
			wantDeleteHeld(t, store, first, second, "while both wait")
			if got := statusOf(t, store, first.ProjectID); got != string(domain.StatusPendingDeletion) {
				t.Fatalf("the refused delete left the first %s", got)
			}
			if err := setStatus(t, store, second, domain.StatusPaused); err != nil {
				t.Fatalf("take the second back: %v", err)
			}
			wantDeleteHeld(t, store, first, second, "after the other was taken back")
			var left int
			if err := store.db.QueryRow(`SELECT count(*) FROM apps WHERE project_id = $1`, first.ProjectID).Scan(&left); err != nil || left != apps {
				t.Fatalf("apps left: %d, %v", left, err)
			}
		})
	}
}

func TestTheWaitingDatabaseWithoutTheAppsGoesAloneThenTheOther(t *testing.T) {
	store, first, second := bothWaiting(t, true)
	if _, err := store.BeginDeletion(second.ProjectID, nil); err != nil {
		t.Fatalf("delete the second now: %v", err)
	}
	if got := statusOf(t, store, first.ProjectID); got != string(domain.StatusPendingDeletion) {
		t.Fatalf("the first is %s", got)
	}
	if _, err := store.BeginDeletion(first.ProjectID, nil); err != nil {
		t.Fatalf("then the first: %v", err)
	}
}

func TestADeleteNowAndATakeBackAtOnceNeverBothWin(t *testing.T) {
	store, first, second := bothWaiting(t, true)
	for round := 0; round < 20; round++ {
		var claim, back error
		var both sync.WaitGroup
		both.Add(2)
		go func() { defer both.Done(); _, claim = store.BeginDeletion(first.ProjectID, nil) }()
		go func() {
			defer both.Done()
			row := *second
			row.Status = string(domain.StatusPaused)
			back = store.Update(&row)
		}()
		both.Wait()
		if !errors.Is(claim, storage.ErrDatabaseHoldsProjectApps) || back != nil {
			t.Fatalf("round %d: claim %v, take back %v", round, claim, back)
		}
		if err := setStatus(t, store, second, domain.StatusPendingDeletion); err != nil {
			t.Fatalf("round %d: schedule again: %v", round, err)
		}
	}
}

func TestTheSecondCannotBeTakenBackOnceTheFirstIsBeingDeleted(t *testing.T) {
	store, first, second := bothWaiting(t, true)
	for _, id := range []string{second.ProjectID, first.ProjectID} {
		if _, err := store.BeginDeletion(id, nil); err != nil {
			t.Fatalf("delete %s now: %v", id, err)
		}
	}
	if err := setStatus(t, store, second, domain.StatusPaused); err == nil {
		t.Fatal("the second was taken back after the first had begun to go")
	}
	if got := statusOf(t, store, second.ProjectID); got != string(domain.StatusDeleting) {
		t.Fatalf("the second is %s", got)
	}
}
