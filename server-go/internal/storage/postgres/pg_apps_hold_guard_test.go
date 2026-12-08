//go:build integration

package postgres

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-946: a database's apps and sites are filed under its id and its delete purges them. While a sibling
// stays, the delete is refused, whichever namespace the database lives in.

func fileApp(t *testing.T, store *Store, projectID string) {
	t.Helper()
	if _, err := store.db.Exec(`INSERT INTO apps (project_id, id, name, status, version, doc, created_at, updated_at, container_id)
		SELECT project_id, 'app-1', 'web', 'RUNNING', 1, '{}', NOW(), NOW(), container_id FROM database_instances WHERE project_id = $1`, projectID); err != nil {
		t.Fatalf("file an app under %s: %v", projectID, err)
	}
}

func fileSite(t *testing.T, store *Store, projectID string) {
	t.Helper()
	if _, err := store.db.Exec(`INSERT INTO sites (id, project_id, name, hostname, kind, spa_fallback, created_by, created_at, updated_at, container_id)
		SELECT 'site-1', project_id, 'www', 'www.example.test', 'static', false, 'u', NOW(), NOW(), container_id FROM database_instances WHERE project_id = $1`, projectID); err != nil {
		t.Fatalf("file a site under %s: %v", projectID, err)
	}
}

func clearFiled(t *testing.T, store *Store, projectID string) {
	t.Helper()
	for _, statement := range []string{`DELETE FROM apps WHERE project_id = $1`, `DELETE FROM sites WHERE project_id = $1`} {
		if _, err := store.db.Exec(statement, projectID); err != nil {
			t.Fatal(err)
		}
	}
}

func TestStoreRefusesDeletingADatabaseWithAppsWhileASiblingStays(t *testing.T) {
	for name, file := range map[string]func(*testing.T, *Store, string){"an app": fileApp, "a site": fileSite} {
		t.Run(name, func(t *testing.T) {
			store, _, second, _ := legacyWithSibling(t)
			file(t, store, second.ProjectID)

			if _, err := store.BeginDeletion(second.ProjectID, nil); !errors.Is(err, storage.ErrDatabaseHoldsApps) {
				t.Fatalf("delete the sibling that holds %s: got %v, want ErrDatabaseHoldsApps", name, err)
			}
			if row, _ := store.FindByProjectID(second.ProjectID); row.Status != "ACTIVE" {
				t.Fatalf("the row is %s after a refused delete", row.Status)
			}
			if err := setStatus(t, store, second, domain.StatusPendingDeletion); !errors.Is(err, storage.ErrDatabaseHoldsApps) {
				t.Fatalf("schedule it: got %v, want ErrDatabaseHoldsApps", err)
			}
			clearFiled(t, store, second.ProjectID)
			second.Status = "ACTIVE"
			if _, err := store.BeginDeletion(second.ProjectID, nil); err != nil {
				t.Fatalf("delete it once nothing is filed under it: %v", err)
			}
		})
	}
}

func TestStoreAllowsDeletingTheLastDatabaseWithApps(t *testing.T) {
	store, first, second, _ := legacyWithSibling(t)
	fileApp(t, store, first.ProjectID)
	if _, err := store.BeginDeletion(second.ProjectID, nil); err != nil {
		t.Fatalf("delete the sibling: %v", err)
	}
	if _, err := store.BeginDeletion(first.ProjectID, nil); err != nil {
		t.Fatalf("delete the last database with an app filed under it: %v", err)
	}
}

func TestSiblingStaysIgnoresASiblingThatIsLeaving(t *testing.T) {
	store, first, second, _ := legacyWithSibling(t)
	stays, err := store.SiblingStays(context.Background(), first.ProjectID)
	if err != nil || !stays {
		t.Fatalf("a live sibling: stays=%v err=%v", stays, err)
	}
	if err := setStatus(t, store, second, domain.StatusPendingDeletion); err != nil {
		t.Fatal(err)
	}
	if stays, _ = store.SiblingStays(context.Background(), first.ProjectID); stays {
		t.Fatal("a sibling scheduled for deletion counted as staying")
	}
	second.Status = "DELETING"
	if _, err := store.db.Exec(`UPDATE database_instances SET status = 'DELETING' WHERE project_id = $1`, second.ProjectID); err != nil {
		t.Fatal(err)
	}
	if stays, _ = store.SiblingStays(context.Background(), first.ProjectID); stays {
		t.Fatal("a sibling being deleted counted as staying")
	}
}

func TestStoreRefusesASecondDatabaseWithATakenNameEvenOneBeingDeleted(t *testing.T) {
	store, org := budgetOrg(t, 4000)
	first := instanceRow("proj-first", org)
	first.ProjectName = "shop"
	if err := store.Create(first); err != nil {
		t.Fatal(err)
	}
	container, err := store.ProjectForDatabase(context.Background(), first.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	same := inNamespace("proj-same", org, org+"-proj-same")
	same.ProjectName = "SHOP"
	if err := addMore(store, container.ID, same); !errors.Is(err, storage.ErrDatabaseNameTaken) {
		t.Fatalf("a name the first database has: got %v, want ErrDatabaseNameTaken", err)
	}
	ledger := inNamespace("proj-ledger", org, org+"-proj-ledger")
	ledger.ProjectName = "ledger"
	if err := addMore(store, container.ID, ledger); err != nil {
		t.Fatalf("a name of its own: %v", err)
	}
	if _, err := store.db.Exec(`UPDATE database_instances SET status = 'DELETING' WHERE project_id = $1`, ledger.ProjectID); err != nil {
		t.Fatal(err)
	}
	again := inNamespace("proj-again", org, org+"-proj-again")
	again.ProjectName = "ledger"
	if err := addMore(store, container.ID, again); !errors.Is(err, storage.ErrDatabaseNameTaken) {
		t.Fatalf("a name of a database being deleted: got %v, want ErrDatabaseNameTaken", err)
	}
}

// A database already stopped for its deletion (paused with the deletion reason) is scheduled whatever happened
// beside it meanwhile: refusing now would leave it paused with nothing scheduled. The claim at the end of the
// grace period still refuses while a sibling stays, so nothing is lost.
func TestAStoppedDatabaseIsScheduledAndItsDueClaimStillRefuses(t *testing.T) {
	store, first, _, _ := legacyWithSibling(t)
	if _, err := store.db.Exec(`UPDATE database_instances SET status = 'PAUSED', pause_reason = 'deletion' WHERE project_id = $1`, first.ProjectID); err != nil {
		t.Fatal(err)
	}
	row, err := store.FindByProjectID(first.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if err := setStatus(t, store, row, domain.StatusPendingDeletion); err != nil {
		t.Fatalf("schedule a database stopped for deletion: %v", err)
	}
	if _, err := store.BeginDeletion(first.ProjectID, nil); !errors.Is(err, storage.ErrDatabaseHoldsProjectApps) {
		t.Fatalf("the due claim beside a live sibling: got %v, want ErrDatabaseHoldsProjectApps", err)
	}
	if row, _ := store.FindByProjectID(first.ProjectID); row.Status != string(domain.StatusPendingDeletion) {
		t.Fatalf("row is %s, want it still scheduled", row.Status)
	}
}
