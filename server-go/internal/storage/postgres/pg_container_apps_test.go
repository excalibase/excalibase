//go:build integration

package postgres

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/creditzero"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/planbudget"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// orphanApp is an app whose database is gone: its project id names no database row, but
// its container is the org's, so it still holds the org's CPU and memory.
func orphanApp(t *testing.T, store *Store, org, appID, status string, replicas int) string {
	t.Helper()
	container := containerOnly(t, store, org, domain.ProjectActive)
	doc := `{"tier":"FREE","replicas":` + string(rune('0'+replicas)) + `}`
	mustExec(t, store, `INSERT INTO apps (project_id, id, name, status, version, doc, container_id, created_at)
		VALUES ($1, $2, $2, $3, 1, $4::jsonb, $5, now() - interval '1 day')`, "db-gone-"+appID, appID, status, doc, container)
	return container
}

func TestBudgetSumsAnAppOfAContainerWithNoDatabase(t *testing.T) {
	store, org := zeroStore(t, "cb")
	orphanApp(t, store, org, "a-orphan", "ACTIVE", 2)
	used, err := planbudget.OrgUsage(context.Background(), store.db, org)
	if err != nil {
		t.Fatal(err)
	}
	if used.CPUMilli <= 0 || used.MemoryBytes <= 0 {
		t.Fatalf("an app with no database row still reserves compute: %+v", used)
	}
}

func TestBudgetDoesNotSumAnAppOfAnotherOrgsContainer(t *testing.T) {
	store, org := zeroStore(t, "cc")
	other := creditPerson(t, store, "cd")
	orphanApp(t, store, other, "a-theirs", "ACTIVE", 2)
	used, err := planbudget.OrgUsage(context.Background(), store.db, org)
	if err != nil {
		t.Fatal(err)
	}
	if used.CPUMilli != 0 || used.MemoryBytes != 0 {
		t.Fatalf("another org's app counted: %+v", used)
	}
}

func TestHoldingsListAnAppOfAContainerWithNoDatabase(t *testing.T) {
	store, org := zeroStore(t, "ch")
	fund(t, store, org, 5)
	orphanApp(t, store, org, "a-orphan", "ACTIVE", 1)
	held, err := NewCreditZeroStore(store).Holdings(context.Background(), org)
	if err != nil {
		t.Fatal(err)
	}
	if got := heldByID(held, "a-orphan"); got.ServiceID == "" || got.CPUMilli <= 0 {
		t.Fatalf("credit must be able to pause an app that has no database: %+v", held.Pausable)
	}
}

func TestACreditTransitionIsSeenForAnAppOfAContainerWithNoDatabase(t *testing.T) {
	store, org := zeroStore(t, "ct")
	fund(t, store, org, 5)
	orphanApp(t, store, org, "a-orphan", "RESUMING", 1)
	held, err := NewCreditZeroStore(store).Holdings(context.Background(), org)
	if err != nil {
		t.Fatal(err)
	}
	if !held.Transitioning {
		t.Fatal("an app resuming in a container with no database holds the org's pass")
	}
}

func TestAbuseSuspensionAppsRead(t *testing.T) {
	_, console := consoleFixture(t)
	store := &Store{db: console.db}
	container := containerOnly(t, store, "o-cust", domain.ProjectActive)
	mustExec(t, store, `INSERT INTO apps (project_id, id, name, status, doc, container_id) VALUES ('db-gone', 'a-orphan', 'a-orphan', 'ACTIVE', '{"replicas":1}'::jsonb, $1)`, container)
	apps, err := console.OwnedApps(context.Background(), "u-cust")
	if err != nil {
		t.Fatal(err)
	}
	for _, app := range apps {
		if app.AppID == "a-orphan" {
			return
		}
	}
	t.Fatalf("a suspended owner's app in a container with no database must be stopped too: %+v", apps)
}

func TestAbuseSuspensionDoesNotListAnotherOrgsContainerApp(t *testing.T) {
	_, console := consoleFixture(t)
	store := &Store{db: console.db}
	container := containerOnly(t, store, "o-other", domain.ProjectActive)
	mustExec(t, store, `INSERT INTO apps (project_id, id, name, status, doc, container_id) VALUES ('db-gone', 'a-theirs', 'a-theirs', 'ACTIVE', '{"replicas":1}'::jsonb, $1)`, container)
	apps, err := console.OwnedApps(context.Background(), "u-cust")
	if err != nil {
		t.Fatal(err)
	}
	for _, app := range apps {
		if app.AppID == "a-theirs" {
			t.Fatalf("another org's app listed for the suspension: %+v", app)
		}
	}
}

func pausedContainer(t *testing.T, store *Store, serviceID string) string {
	t.Helper()
	var container sql.NullString
	if err := store.db.QueryRow(`SELECT container_id FROM credit_paused_services WHERE service_id = $1`, serviceID).Scan(&container); err != nil {
		t.Fatalf("read the pause row of %s: %v", serviceID, err)
	}
	return container.String
}

func TestOldCreditPauseRowsKeepNativeIds(t *testing.T) {
	store, org := zeroStore(t, "cn")
	container := orphanApp(t, store, org, "a-orphan", "ACTIVE", 1)
	zero := NewCreditZeroStore(store)
	row := creditzero.Paused{Kind: creditzero.KindApp, ProjectID: "db-gone-a-orphan", ServiceID: "a-orphan", Name: "web"}
	if err := zero.RecordPause(context.Background(), org, row); err != nil {
		t.Fatal(err)
	}
	if got := pausedContainer(t, store, "a-orphan"); got != container {
		t.Fatalf("an app row carries its container even when its database is gone: %q want %q", got, container)
	}
	rows, err := zero.Paused(context.Background(), org)
	if err != nil || len(rows) != 1 || rows[0].ProjectID != "db-gone-a-orphan" || rows[0].ServiceID != "a-orphan" || rows[0].ContainerID != container {
		t.Fatalf("native ids are kept and the container is read: %+v %v", rows, err)
	}
}

func TestCreditPauseNewKindsUseServicePauses(t *testing.T) {
	store, org := zeroStore(t, "cs")
	container := containerOnly(t, store, org, domain.ProjectActive)
	zero := NewCreditZeroStore(store)
	ctx := context.Background()
	row := creditzero.Paused{Kind: "valkey", ContainerID: container, ServiceID: "vk-1", Name: "cache"}
	if err := zero.RecordPause(ctx, org, row); err != nil {
		t.Fatal(err)
	}
	var native int
	mustScan(t, store, &native, `SELECT count(*) FROM credit_paused_services WHERE service_id = 'vk-1'`)
	if native != 0 {
		t.Fatal("a kind the old table does not allow must not be written to it")
	}
	rows, err := zero.Paused(ctx, org)
	if err != nil || len(rows) != 1 || rows[0].Kind != "valkey" || rows[0].ContainerID != container || rows[0].State != creditzero.HoldPaused {
		t.Fatalf("the new kind is listed from service_pauses: %+v %v", rows, err)
	}
	if err := zero.ForgetPause(ctx, org, row); err != nil {
		t.Fatal(err)
	}
	if rows, _ := zero.Paused(ctx, org); len(rows) != 0 {
		t.Fatalf("forgotten: %+v", rows)
	}
}

func TestANewKindWithNoContainerIsRefused(t *testing.T) {
	store, org := zeroStore(t, "cr")
	err := NewCreditZeroStore(store).RecordPause(context.Background(), org, creditzero.Paused{Kind: "valkey", ServiceID: "vk-1"})
	if err == nil {
		t.Fatal("a pause of a new kind names its container: none is a refusal, never a row with no owner")
	}
}

func mustScan(t *testing.T, store *Store, dest any, query string, args ...any) {
	t.Helper()
	if err := store.db.QueryRow(query, args...).Scan(dest); err != nil {
		t.Fatal(err)
	}
}

func TestHoldingsCarryTheContainerOfAnAppWithNoDatabase(t *testing.T) {
	store, org := zeroStore(t, "cq")
	fund(t, store, org, 5)
	container := orphanApp(t, store, org, "a-orphan", "ACTIVE", 1)
	held, err := NewCreditZeroStore(store).Holdings(context.Background(), org)
	if err != nil {
		t.Fatal(err)
	}
	if got := heldByID(held, "a-orphan"); got.ContainerID != container {
		t.Fatalf("the service names its container: %+v", got)
	}
}

func TestTwoContainersKeepTheirOwnPauseOfTheSameServiceId(t *testing.T) {
	store, org := zeroStore(t, "ct")
	first := containerOnly(t, store, org, domain.ProjectActive)
	second := containerOnly(t, store, org, domain.ProjectActive)
	zero := NewCreditZeroStore(store)
	ctx := context.Background()
	for _, container := range []string{first, second} {
		if err := zero.RecordPause(ctx, org, creditzero.Paused{Kind: "valkey", ContainerID: container, ServiceID: "cache", Name: "cache"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := zero.ForgetPause(ctx, org, creditzero.Paused{Kind: "valkey", ContainerID: first, ServiceID: "cache"}); err != nil {
		t.Fatal(err)
	}
	rows, err := zero.Paused(ctx, org)
	if err != nil || len(rows) != 1 || rows[0].ContainerID != second {
		t.Fatalf("forgetting one container's pause must leave the other's: %+v %v", rows, err)
	}
}

// containerWithPause is an empty container with a pause row of a newer kind, as credit leaves it.
func containerWithPause(t *testing.T, store *Store, org string) string {
	t.Helper()
	container := containerOnly(t, store, org, domain.ProjectActive)
	pause := creditzero.Paused{Kind: "valkey", ContainerID: container, ServiceID: "vk-1", Name: "cache"}
	if err := NewCreditZeroStore(store).RecordPause(context.Background(), org, pause); err != nil {
		t.Fatal(err)
	}
	return container
}

func pauseRowsOf(t *testing.T, store *Store, container string) int {
	t.Helper()
	var rows int
	mustScan(t, store, &rows, `SELECT count(*) FROM service_pauses WHERE container_id = $1`, container)
	return rows
}

// A pause row means nothing once its container is gone, so each code path that deletes a
// container removes its rows in the same transaction.
func TestDeleteProjectRemovesThePauseRowsOfItsContainer(t *testing.T) {
	store, org := zeroStore(t, "cd")
	container := containerWithPause(t, store, org)
	err := store.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error { return w.DeleteProject(context.Background(), container) })
	if err != nil {
		t.Fatalf("a pause row must not keep its container from being deleted: %v", err)
	}
	if left := pauseRowsOf(t, store, container); left != 0 {
		t.Fatalf("%d pause rows outlive their container", left)
	}
}

func TestDeleteEmptyProjectRemovesThePauseRowsOfItsContainer(t *testing.T) {
	store, org := zeroStore(t, "ce")
	container := containerWithPause(t, store, org)
	err := store.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error { return w.DeleteEmptyProject(context.Background(), container) })
	if err != nil {
		t.Fatalf("a pause row must not keep an empty container from being deleted: %v", err)
	}
	if left := pauseRowsOf(t, store, container); left != 0 {
		t.Fatalf("%d pause rows outlive their container", left)
	}
}

// A refused delete leaves the container and its pause rows as they were.
func TestDeleteEmptyProjectOfAContainerWithAnAppKeepsItsPauseRows(t *testing.T) {
	store, org := zeroStore(t, "cf")
	container := containerWithPause(t, store, org)
	mustExec(t, store, `INSERT INTO apps (project_id, id, name, status, version, doc, container_id) VALUES ('db-held', 'a1', 'a1', 'RUNNING', 1, '{}'::jsonb, $1)`, container)
	err := store.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error { return w.DeleteEmptyProject(context.Background(), container) })
	if !errors.Is(err, storage.ErrContainerNotEmpty) {
		t.Fatalf("err = %v, want ErrContainerNotEmpty", err)
	}
	if left := pauseRowsOf(t, store, container); left != 1 {
		t.Fatalf("a refused delete must keep the container's pause rows, found %d", left)
	}
}

// The sweep never deletes a container a pause row holds; finish-teardown clears derived rows first.
func TestSweepWaitsForPauseRowsUntilTheyAreCleared(t *testing.T) {
	store, org := zeroStore(t, "cg")
	container := containerWithPause(t, store, org)
	mustExec(t, store, `UPDATE projects SET status = 'DELETED' WHERE id = $1`, container)
	if removed, err := store.SweepContainer(context.Background(), container); err != nil || removed {
		t.Fatalf("a container a pause row holds stays: removed=%v err=%v", removed, err)
	}
	if err := store.ClearDerivedRows(context.Background(), container); err != nil {
		t.Fatal(err)
	}
	if removed, err := store.SweepContainer(context.Background(), container); err != nil || !removed {
		t.Fatalf("once cleared the sweep removes it: removed=%v err=%v", removed, err)
	}
}

func containerWithServiceRows(t *testing.T, store *Store, org string) string {
	t.Helper()
	container := containerWithPause(t, store, org)
	mustExec(t, store, `INSERT INTO service_metrics (container_id, kind, service_id) VALUES ($1, 'valkey', 'vk-1')`, container)
	return container
}

// Metrics are samples of a service that is gone; they go with the container.
func TestDeletingAContainerRemovesItsMetricSamples(t *testing.T) {
	for name, remove := range map[string]func(storage.ProjectWriter, string) error{
		"DeleteProject":      func(w storage.ProjectWriter, id string) error { return w.DeleteProject(context.Background(), id) },
		"DeleteEmptyProject": func(w storage.ProjectWriter, id string) error { return w.DeleteEmptyProject(context.Background(), id) },
	} {
		t.Run(name, func(t *testing.T) {
			store, org := zeroStore(t, "cm")
			container := containerWithServiceRows(t, store, org)
			err := store.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error { return remove(w, container) })
			if err != nil {
				t.Fatalf("a metric sample must not keep its container from being deleted: %v", err)
			}
			var left int
			mustScan(t, store, &left, `SELECT count(*) FROM service_metrics WHERE container_id = $1`, container)
			if left != 0 {
				t.Fatalf("%d metric samples outlive their container", left)
			}
		})
	}
}

// A backup record outlives the delete: it is refused with a typed error, and nothing else is removed.
func TestDeletingAContainerWithBackupsIsRefusedAndKeepsEverything(t *testing.T) {
	for name, remove := range map[string]func(storage.ProjectWriter, string) error{
		"DeleteProject":      func(w storage.ProjectWriter, id string) error { return w.DeleteProject(context.Background(), id) },
		"DeleteEmptyProject": func(w storage.ProjectWriter, id string) error { return w.DeleteEmptyProject(context.Background(), id) },
	} {
		t.Run(name, func(t *testing.T) {
			store, org := zeroStore(t, "cb")
			container := containerWithServiceRows(t, store, org)
			mustExec(t, store, `INSERT INTO service_backups (id, container_id, kind, service_id, status, location) VALUES ('bk-1', $1, 'valkey', 'vk-1', 'COMPLETED', 's3://b/1')`, container)
			err := store.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error { return remove(w, container) })
			if !errors.Is(err, storage.ErrContainerHasBackups) {
				t.Fatalf("err = %v, want ErrContainerHasBackups", err)
			}
			var backups, metrics, pauses int
			mustScan(t, store, &backups, `SELECT count(*) FROM service_backups WHERE container_id = $1`, container)
			mustScan(t, store, &metrics, `SELECT count(*) FROM service_metrics WHERE container_id = $1`, container)
			pauses = pauseRowsOf(t, store, container)
			if backups != 1 || metrics != 1 || pauses != 1 {
				t.Fatalf("a refused delete keeps the backup and what it was removing: backups=%d metrics=%d pauses=%d", backups, metrics, pauses)
			}
		})
	}
}
