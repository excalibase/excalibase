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
	nativeMigration = 156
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

func TestLegacyContainerWithNullLegacyIdStillMirrorsAndFreesItsSlot(t *testing.T) {
	store := strictStore(t)
	permitKeyReuse(t, store)
	oldInsert(t, store, "proj-taken", "org-1")
	first := containerIDOf(t, store, "proj-taken")
	mustExec(t, store, `UPDATE database_instances SET project_id = 'proj-renamed-away' WHERE project_id = 'proj-taken'`)
	// a key is never renamed in production; the test frees the old key's aliases as a delete would
	mustExec(t, store, `DELETE FROM database_aliases WHERE database_key = 'proj-taken'`)
	oldInsert(t, store, "proj-taken", "org-1")
	second := containerIDOf(t, store, "proj-taken")
	if second == first || containerByID(t, store, second).LegacyID.Valid {
		t.Fatalf("setup: want a made container with no legacy id, got %s", second)
	}
	var native bool
	if err := store.db.QueryRow(`SELECT native FROM projects WHERE id = $1`, second).Scan(&native); err != nil {
		t.Fatal(err)
	}
	if native {
		t.Fatal("a container made for a legacy database is not native")
	}
	legacyUpdate(t, store, "proj-taken", func(inst *domain.DatabaseInstance) { inst.Status = string(domain.StatusPendingDeletion) })
	if got := containerByID(t, store, second).Status; got != "PENDING_DELETION" {
		t.Fatalf("a legacy container keeps mirroring, status %q", got)
	}
	if err := store.Delete("proj-taken"); err != nil {
		t.Fatal(err)
	}
	if syncInt(t, store, `SELECT count(*) FROM projects WHERE id = $1`, second) != 0 {
		t.Fatal("a legacy container goes with its last database")
	}
}

func TestContainerCreatedBeforeTheMigrationIsNative(t *testing.T) {
	ownServer(t)
	store := strictStore(t)
	if err := store.migrateTo(versionBeforeNative(t)); err != nil {
		t.Fatal(err)
	}
	seedOrg(t, store, "org-before")
	empty := containerOnly(t, store, "org-before", domain.ProjectActive)
	oldBinaryInsert(t, store, "proj-before", "org-before")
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
	legacyUpdate(t, store, "proj-native-3", func(inst *domain.DatabaseInstance) { inst.Namespace = "its-own-namespace" })
	parity, err := store.ContainerParity(context.Background())
	if err != nil || parity.Drift != 0 {
		t.Fatalf("a native container's namespace legitimately differs from its database's: %+v %v", parity, err)
	}
}
