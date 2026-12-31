//go:build integration

package postgres

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/dbid"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

func aliasRows(t *testing.T, store *Store) map[string]string {
	t.Helper()
	rows, err := store.db.Query(`SELECT alias_id, database_key FROM database_aliases`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := map[string]string{}
	for rows.Next() {
		var alias, key string
		if err := rows.Scan(&alias, &key); err != nil {
			t.Fatal(err)
		}
		got[alias] = key
	}
	return got
}

func publicIDOf(t *testing.T, store *Store, key string) string {
	t.Helper()
	var id string
	if err := store.db.QueryRow(`SELECT public_id FROM database_instances WHERE project_id = $1`, key).Scan(&id); err != nil {
		t.Fatalf("public id of %s: %v", key, err)
	}
	return id
}

func legacyRow(t *testing.T, store *Store, key string) {
	t.Helper()
	mustExec(t, store, `INSERT INTO database_instances (project_id, org_id, owner_id, status, project_name, namespace, storage_size, no_database)
		VALUES ($1, 'org-1', 'u-1', 'ACTIVE', 'Legacy', 'ns-legacy', '1Gi', FALSE)`, key)
}

// Backfill: proj-X becomes db-X, a taken derivation gets a random db- id, and both
// spellings resolve. Same rows give the same ids.
func TestPublicIdBackfillIsUniqueAndDeterministic(t *testing.T) {
	ownServer(t)
	store := testStore(t)
	if err := store.migrateTo(155); err != nil {
		t.Fatal(err)
	}
	legacyRow(t, store, "proj-aaa")
	legacyRow(t, store, "proj-bbb")
	legacyRow(t, store, "db-bbb") // takes the derivation of proj-bbb
	if err := store.migrateTo(163); err != nil {
		t.Fatal(err)
	}
	if got := publicIDOf(t, store, "proj-aaa"); got != "db-aaa" {
		t.Errorf("proj-aaa public id = %s, want db-aaa", got)
	}
	if got := publicIDOf(t, store, "db-bbb"); got != "db-bbb" {
		t.Errorf("a db- key keeps itself, got %s", got)
	}
	collided := publicIDOf(t, store, "proj-bbb")
	if collided == "db-bbb" || !domain.IsCanonicalDatabaseID(collided) {
		t.Errorf("proj-bbb must get a different db- id, got %s", collided)
	}
	aliases := aliasRows(t, store)
	for alias, key := range map[string]string{"proj-aaa": "proj-aaa", "db-aaa": "proj-aaa", "proj-bbb": "proj-bbb", collided: "proj-bbb", "db-bbb": "db-bbb"} {
		if aliases[alias] != key {
			t.Errorf("alias %s -> %q, want %s", alias, aliases[alias], key)
		}
	}
	if len(aliases) != 5 {
		t.Errorf("%d aliases, want 5: %v", len(aliases), aliases)
	}
}

// A new database's aliases land in the transaction of its insert.
func TestNewDbKeyAliasInsertedInSameTransaction(t *testing.T) {
	store := testStore(t)
	if err := store.Create(instanceRow("db-fresh0001", "org-a")); err != nil {
		t.Fatal(err)
	}
	if err := store.Create(instanceRow("proj-legacy01", "org-a")); err != nil {
		t.Fatal(err)
	}
	aliases := aliasRows(t, store)
	for alias, key := range map[string]string{"db-fresh0001": "db-fresh0001", "proj-legacy01": "proj-legacy01", "db-legacy01": "proj-legacy01"} {
		if aliases[alias] != key {
			t.Errorf("alias %s -> %q, want %s", alias, aliases[alias], key)
		}
	}
}

// The primary key refuses a new db- key that a legacy database already holds as its public id.
func TestANewDbKeyCannotTakeALegacyDatabasesPublicId(t *testing.T) {
	store := testStore(t)
	if err := store.Create(instanceRow("proj-taken01", "org-a")); err != nil {
		t.Fatal(err)
	}
	if err := store.Create(instanceRow("db-taken01", "org-a")); err == nil {
		t.Fatal("db-taken01 collides with the public id of proj-taken01 and must be refused")
	}
	if _, err := store.FindByProjectID("db-taken01"); err != nil {
		t.Errorf("the refused insert must leave no row: %v", err)
	}
}

func TestDeletingADatabaseDropsItsAliases(t *testing.T) {
	store := testStore(t)
	if err := store.Create(instanceRow("proj-gone0001", "org-a")); err != nil {
		t.Fatal(err)
	}
	if err := store.Delete("proj-gone0001"); err != nil {
		t.Fatal(err)
	}
	if aliases := aliasRows(t, store); len(aliases) != 0 {
		t.Errorf("aliases left after delete: %v", aliases)
	}
}

func TestDatabaseKeyResolvesEitherSpelling(t *testing.T) {
	store := testStore(t)
	if err := store.Create(instanceRow("proj-look0001", "org-a")); err != nil {
		t.Fatal(err)
	}
	for _, alias := range []string{"proj-look0001", "db-look0001"} {
		key, found, err := store.DatabaseKey(context.Background(), alias)
		if err != nil || !found || key != "proj-look0001" {
			t.Errorf("DatabaseKey(%s) = %q %v %v", alias, key, found, err)
		}
	}
	if _, found, err := store.DatabaseKey(context.Background(), "db-nothere"); found || err != nil {
		t.Errorf("unknown: found=%v err=%v", found, err)
	}
}

// A database added through the v2 writer is seen at once, not after the cached miss expires.
func TestV2InsertDatabaseDropsTheCachedMissOfItsId(t *testing.T) {
	store := testStore(t)
	seedOrg(t, store, "org-v2alias")
	container := containerOnly(t, store, "org-v2alias", domain.ProjectActive)
	resolver := dbid.NewResolver(store, dbid.Options{Miss: time.Hour})
	store.SetAliasListener(resolver.InvalidateKey)
	if _, found, err := resolver.Resolve(context.Background(), "proj-v2alias01"); err != nil || found {
		t.Fatalf("before the insert: found=%v err=%v", found, err)
	}
	if err := v2InsertDatabase(store, container, instanceRow("proj-v2alias01", "org-v2alias")); err != nil {
		t.Fatal(err)
	}
	key, found, err := resolver.Resolve(context.Background(), "proj-v2alias01")
	if err != nil || !found || key != "proj-v2alias01" {
		t.Errorf("right after the insert: key=%q found=%v err=%v", key, found, err)
	}
}

// A write that rolls back changes nothing, so it tells nobody.
func TestV2InsertDatabaseRolledBackDoesNotNotify(t *testing.T) {
	store := testStore(t)
	seedOrg(t, store, "org-v2roll")
	container := containerOnly(t, store, "org-v2roll", domain.ProjectActive)
	var told []string
	store.SetAliasListener(func(key string) { told = append(told, key) })
	ctx := context.Background()
	err := store.WithV2Writer(ctx, func(w storage.ProjectWriter) error {
		if err := w.InsertDatabase(ctx, instanceRow("proj-v2roll01", "org-v2roll"), container); err != nil {
			return err
		}
		return errors.New("later step failed")
	})
	if err == nil || len(told) != 0 {
		t.Errorf("err=%v told=%v, want a failure and no notice", err, told)
	}
}

// A read replica is a database of its own: it gets its own public id and aliases, never its source's.
func TestAReadReplicaGetsItsOwnAliasesAndDropsThemOnDelete(t *testing.T) {
	store := testStore(t)
	source := instanceRow("proj-asrc0001", "org-a")
	replica := instanceRow("proj-arep0001", "org-a")
	replica.Kind, replica.SourceProjectID = domain.KindReadReplica, source.ProjectID
	for _, inst := range []*domain.DatabaseInstance{source, replica} {
		if err := store.Create(inst); err != nil {
			t.Fatalf("Create %s: %v", inst.ProjectID, err)
		}
	}
	aliases := aliasRows(t, store)
	for alias, key := range map[string]string{"proj-asrc0001": "proj-asrc0001", "db-asrc0001": "proj-asrc0001", "proj-arep0001": "proj-arep0001", "db-arep0001": "proj-arep0001"} {
		if aliases[alias] != key {
			t.Errorf("alias %s -> %q, want %s", alias, aliases[alias], key)
		}
	}
	if err := store.Delete("proj-arep0001"); err != nil {
		t.Fatal(err)
	}
	after := aliasRows(t, store)
	for _, gone := range []string{"proj-arep0001", "db-arep0001"} {
		if _, left := after[gone]; left {
			t.Errorf("the deleted replica still has alias %s: %v", gone, after)
		}
	}
	for _, kept := range []string{"proj-asrc0001", "db-asrc0001"} {
		if after[kept] != "proj-asrc0001" {
			t.Errorf("the source lost alias %s: %v", kept, after)
		}
	}
}

func TestDatabaseAliasesListsDbIDsUpToTheLimit(t *testing.T) {
	store := testStore(t)
	for _, key := range []string{"proj-list0001", "db-list0002", "db-list0003"} {
		if err := store.Create(instanceRow(key, "org-a")); err != nil {
			t.Fatal(err)
		}
	}
	aliases, err := store.DatabaseAliases(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"db-list0001": "proj-list0001", "db-list0002": "db-list0002", "db-list0003": "db-list0003"}
	got := map[string]string{}
	for _, alias := range aliases {
		got[alias.ID] = alias.Key
	}
	if len(got) != len(want) {
		t.Errorf("listed %v, want %v", got, want)
	}
	for id, key := range want {
		if got[id] != key {
			t.Errorf("%s -> %q, want %s", id, got[id], key)
		}
	}
	if aliases, err := store.DatabaseAliases(context.Background(), 2); err != nil || len(aliases) != 2 {
		t.Errorf("with limit 2: %d ids, %v", len(aliases), err)
	}
}
