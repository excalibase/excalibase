//go:build integration

package postgres

import (
	"context"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

const (
	nativeOrg       = "org-native"
	nativeMigration = 162
)

// versionBeforeNative is the highest migration below the native one.
func versionBeforeNative(t *testing.T) uint {
	t.Helper()
	entries, err := os.ReadDir("migrations")
	if err != nil {
		t.Fatal(err)
	}
	var highest uint
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".up.sql") {
			continue
		}
		number, err := strconv.Atoi(name[:6])
		if err == nil && number < nativeMigration && uint(number) > highest {
			highest = uint(number)
		}
	}
	return highest
}

// nativeWithDatabase is a container the API made empty, with one database the add put in it.
func nativeWithDatabase(t *testing.T, store *Store, database string) string {
	t.Helper()
	seedOrg(t, store, nativeOrg)
	container := containerOnly(t, store, nativeOrg, domain.ProjectActive)
	if err := v2InsertDatabase(store, container, instanceRow(database, nativeOrg)); err != nil {
		t.Fatal(err)
	}
	return container
}

func TestNativeContainerStatusIsNotMirroredFromItsDatabase(t *testing.T) {
	store := testStore(t)
	container := nativeWithDatabase(t, store, "proj-native-1")
	mustExec(t, store, `UPDATE database_instances SET status = 'PENDING_DELETION', namespace = 'ns-of-the-database' WHERE project_id = 'proj-native-1'`)
	row := containerByID(t, store, container)
	if row.Status != string(domain.ProjectActive) || row.Namespace == "ns-of-the-database" {
		t.Fatalf("a native container is not driven by its database: %+v", row)
	}
}

func TestDeletingTheAddedDatabaseKeepsTheContainer(t *testing.T) {
	store := testStore(t)
	container := nativeWithDatabase(t, store, "proj-native-2")
	mustExec(t, store, `DELETE FROM database_instances WHERE project_id = 'proj-native-2'`)
	if syncInt(t, store, `SELECT count(*) FROM projects WHERE id = $1`, container) != 1 {
		t.Fatal("the last database of a native container took the container with it")
	}
}

func TestLegacyContainerWithNullLegacyIdStillMirrorsAndFreesItsSlot(t *testing.T) {
	store := testStore(t)
	oldInsert(t, store, "proj-taken", "org-1")
	first := containerIDOf(t, store, "proj-taken")
	mustExec(t, store, `UPDATE database_instances SET project_id = 'proj-renamed-away' WHERE project_id = 'proj-taken'`)
	oldInsert(t, store, "proj-taken", "org-1")
	second := containerIDOf(t, store, "proj-taken")
	if second == first || containerByID(t, store, second).LegacyID.Valid {
		t.Fatalf("setup: want a trigger-made container with no legacy id, got %s", second)
	}
	var native bool
	if err := store.db.QueryRow(`SELECT native FROM projects WHERE id = $1`, second).Scan(&native); err != nil {
		t.Fatal(err)
	}
	if native {
		t.Fatal("a trigger-made container is not native")
	}
	mustExec(t, store, `UPDATE database_instances SET status = 'PENDING_DELETION' WHERE project_id = 'proj-taken'`)
	if got := containerByID(t, store, second).Status; got != "PENDING_DELETION" {
		t.Fatalf("a trigger-made container keeps mirroring, status %q", got)
	}
	mustExec(t, store, `DELETE FROM database_instances WHERE project_id = 'proj-taken'`)
	if syncInt(t, store, `SELECT count(*) FROM projects WHERE id = $1`, second) != 0 {
		t.Fatal("a trigger-made container goes with its last database")
	}
}

func TestContainerCreatedBeforeTheMigrationIsNative(t *testing.T) {
	store := testStore(t)
	if err := store.migrateTo(versionBeforeNative(t)); err != nil {
		t.Fatal(err)
	}
	seedOrg(t, store, "org-before")
	empty := containerOnly(t, store, "org-before", domain.ProjectActive)
	oldInsert(t, store, "proj-before", "org-before")
	trigger := containerIDOf(t, store, "proj-before")
	if err := store.migrateTo(nativeMigration); err != nil {
		t.Fatal(err)
	}
	var emptyNative, triggerNative bool
	if err := store.db.QueryRow(`SELECT native FROM projects WHERE id = $1`, empty).Scan(&emptyNative); err != nil {
		t.Fatal(err)
	}
	if err := store.db.QueryRow(`SELECT native FROM projects WHERE id = $1`, trigger).Scan(&triggerNative); err != nil {
		t.Fatal(err)
	}
	if !emptyNative || triggerNative {
		t.Fatalf("an API-made empty container is native (%v) and a trigger-made one is not (%v)", emptyNative, triggerNative)
	}
}

func TestParityIgnoresANativeContainerWithItsDatabase(t *testing.T) {
	store := testStore(t)
	nativeWithDatabase(t, store, "proj-native-3")
	mustExec(t, store, `UPDATE database_instances SET namespace = 'its-own-namespace' WHERE project_id = 'proj-native-3'`)
	parity, err := store.ContainerParity(context.Background())
	if err != nil || parity.Drift != 0 {
		t.Fatalf("a native container's namespace legitimately differs from its database's: %+v %v", parity, err)
	}
}
