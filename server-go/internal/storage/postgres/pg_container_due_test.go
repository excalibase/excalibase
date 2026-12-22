//go:build integration

package postgres

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// pendingContainer is a container the API made, scheduled for deletion, with no database row: the
// shape of prj-kt3inrr3ugix on staging (EXC-1085).
func pendingContainer(t *testing.T, store *Store, org string, due time.Time) string {
	t.Helper()
	project := &domain.Project{OrgID: org, OwnerID: "owner-" + org, Name: "Gone", Namespace: "ns-" + org, Status: domain.ProjectPendingDeletion, DeletionDueAt: &due}
	if err := store.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error { return w.CreateProject(context.Background(), project) }); err != nil {
		t.Fatal(err)
	}
	return project.ID
}

func removeDue(t *testing.T, store *Store, id string, now time.Time, choice storage.BackupChoice) (bool, error) {
	t.Helper()
	return store.RemoveDueContainer(context.Background(), id, now, choice)
}

func TestSweepRemovesDueEmptyNativeContainer(t *testing.T) {
	store := strictStore(t)
	seedOrg(t, store, "org-due")
	now := time.Now()
	id := pendingContainer(t, store, "org-due", now.Add(-time.Hour))
	ids, err := store.DueNativeContainers(context.Background(), now)
	if err != nil || len(ids) != 1 || ids[0] != id {
		t.Fatalf("due = %v, %v; want only %s", ids, err, id)
	}
	gone, err := removeDue(t, store, id, now, storage.KeepBackups)
	if err != nil || !gone || containerExists(t, store, id) {
		t.Fatalf("gone=%v err=%v exists=%v; the due empty container must be removed", gone, err, containerExists(t, store, id))
	}
}

func TestSweepKeepsDueContainerThatHoldsAnApp(t *testing.T) {
	store := strictStore(t)
	seedOrg(t, store, "org-app")
	now := time.Now()
	id := pendingContainer(t, store, "org-app", now.Add(-time.Hour))
	mustExec(t, store, `INSERT INTO apps (project_id, id, name, status, doc, container_id) VALUES ('app-owner', 'a1', 'a1', 'RUNNING', '{}'::jsonb, $1)`, id)
	gone, err := removeDue(t, store, id, now, storage.KeepBackups)
	if !errors.Is(err, storage.ErrContainerNotEmpty) || gone || !containerExists(t, store, id) {
		t.Fatalf("gone=%v err=%v; a container holding an app must stay and say so", gone, err)
	}
}

func TestSweepKeepsContainerNotYetDue(t *testing.T) {
	store := strictStore(t)
	seedOrg(t, store, "org-early")
	now := time.Now()
	id := pendingContainer(t, store, "org-early", now.Add(time.Hour))
	if ids, err := store.DueNativeContainers(context.Background(), now); err != nil || len(ids) != 0 {
		t.Fatalf("due = %v, %v; a container inside its grace is not due", ids, err)
	}
	if gone, err := removeDue(t, store, id, now, storage.KeepBackups); err != nil || gone || !containerExists(t, store, id) {
		t.Fatalf("gone=%v err=%v; the delete itself must re-check the date", gone, err)
	}
}

func TestSweepNeverRemovesARestoredContainer(t *testing.T) {
	store := strictStore(t)
	seedOrg(t, store, "org-back")
	now := time.Now()
	id := pendingContainer(t, store, "org-back", now.Add(-time.Hour))
	mustExec(t, store, `UPDATE projects SET status = 'ACTIVE', deletion_due_at = NULL WHERE id = $1`, id)
	if gone, err := removeDue(t, store, id, now, storage.KeepBackups); err != nil || gone || !containerExists(t, store, id) {
		t.Fatalf("gone=%v err=%v; a container the customer restored after the list was read must stay", gone, err)
	}
}

func TestSweepLeavesAContainerWithADatabaseToTheDatabaseSweep(t *testing.T) {
	store := strictStore(t)
	oldInsert(t, store, "proj-has-db", "org-1")
	id := containerIDOf(t, store, "proj-has-db")
	mustExec(t, store, `UPDATE projects SET status = 'PENDING_DELETION', deletion_due_at = now() - interval '1 hour', native = TRUE WHERE id = $1`, id)
	if ids, err := store.DueNativeContainers(context.Background(), time.Now()); err != nil || len(ids) != 0 {
		t.Fatalf("due = %v, %v; a container with a database row is the database sweep's", ids, err)
	}
}

func TestSweepKeepsBackupsOfADueContainerForThirteenDays(t *testing.T) {
	store := strictStore(t)
	seedOrg(t, store, "org-bk")
	now := time.Now()
	id := pendingContainer(t, store, "org-bk", now.Add(-time.Hour))
	mustExec(t, store, `INSERT INTO service_backups (id, container_id, kind, service_id, status) VALUES ('bk-due', $1, 'valkey', 'v1', 'COMPLETED')`, id)
	if gone, err := removeDue(t, store, id, now, storage.KeepBackups); err != nil || !gone {
		t.Fatalf("gone=%v err=%v", gone, err)
	}
	if n := syncInt(t, store, `SELECT count(*) FROM retained_service_backups WHERE id = 'bk-due' AND retained_until > now() + interval '12 days 23 hours'`); n != 1 {
		t.Fatalf("the backup must be kept for the retention period, found %d such rows", n)
	}
}

func TestSweepDeletesBackupsOfADueContainerWhenTheChoiceSaysSo(t *testing.T) {
	store := strictStore(t)
	seedOrg(t, store, "org-bkdel")
	now := time.Now()
	id := pendingContainer(t, store, "org-bkdel", now.Add(-time.Hour))
	mustExec(t, store, `INSERT INTO service_backups (id, container_id, kind, service_id, status) VALUES ('bk-del', $1, 'valkey', 'v1', 'COMPLETED')`, id)
	if gone, err := removeDue(t, store, id, now, storage.DeleteBackups); err != nil || !gone {
		t.Fatalf("gone=%v err=%v", gone, err)
	}
	if n := syncInt(t, store, `SELECT count(*) FROM retained_service_backups WHERE id = 'bk-del' AND retained_until <= now()`); n != 1 {
		t.Fatalf("a delete-backups choice leaves the record due for the purge at once, found %d", n)
	}
}

func TestSweepNeverRemovesAContainerMidTeardownEvenWithAPastDate(t *testing.T) {
	store := strictStore(t)
	seedOrg(t, store, "org-mid")
	now := time.Now()
	id := pendingContainer(t, store, "org-mid", now.Add(-time.Hour))
	mustExec(t, store, `UPDATE projects SET status = 'DELETING' WHERE id = $1`, id)
	if gone, err := removeDue(t, store, id, now, storage.KeepBackups); err != nil || gone || !containerExists(t, store, id) {
		t.Fatalf("gone=%v err=%v; only a container still scheduled is the sweep's to remove", gone, err)
	}
}

const breakDueDate = `ALTER TABLE projects RENAME COLUMN deletion_due_at TO deletion_due_at_gone`

func TestSweepListFailureIsAnErrorNotAnEmptyList(t *testing.T) {
	store := strictStore(t)
	seedOrg(t, store, "org-list")
	now := time.Now()
	pendingContainer(t, store, "org-list", now.Add(-time.Hour))
	ids, err := store.DueNativeContainers(context.Background(), now)
	if err != nil || len(ids) != 1 {
		t.Fatalf("control: due = %v, %v; want the one container", ids, err)
	}
	mustExec(t, store, breakDueDate)
	if ids, err := store.DueNativeContainers(context.Background(), now); err == nil || len(ids) != 0 {
		t.Fatalf("due = %v, %v; a list that cannot be read must say so, not look like nothing is due", ids, err)
	}
}

func TestSweepLockFailureIsAnErrorAndTheContainerStays(t *testing.T) {
	store := strictStore(t)
	seedOrg(t, store, "org-lock")
	now := time.Now()
	id := pendingContainer(t, store, "org-lock", now.Add(-time.Hour))
	mustExec(t, store, breakDueDate)
	gone, err := removeDue(t, store, id, now, storage.KeepBackups)
	if err == nil || !strings.Contains(err.Error(), "lock a due container") || gone || !containerExists(t, store, id) {
		t.Fatalf("gone=%v err=%v exists=%v; a lock that fails is an error naming the step, and removes nothing", gone, err, containerExists(t, store, id))
	}
}

func TestSweepOrgLockFailureIsAnErrorAndTheContainerStays(t *testing.T) {
	store := strictStore(t)
	seedOrg(t, store, "org-orglock")
	now := time.Now()
	id := pendingContainer(t, store, "org-orglock", now.Add(-time.Hour))
	mustExec(t, store, `ALTER TABLE projects RENAME COLUMN org_id TO org_id_gone`)
	gone, err := removeDue(t, store, id, now, storage.KeepBackups)
	if err == nil || !strings.Contains(err.Error(), "read the container's org") || gone || !containerExists(t, store, id) {
		t.Fatalf("gone=%v err=%v exists=%v; an org lock that fails is an error naming the step, and removes nothing", gone, err, containerExists(t, store, id))
	}
}
