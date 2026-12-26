//go:build integration

package postgres

import (
	"database/sql"
	"strings"
	"sync"
	"testing"
)

// EXC-916: two provisioning pods start together on an empty platform database
// and both migrate. One waiting on golang-migrate's lock holds a transaction
// open, which a CREATE INDEX CONCURRENTLY of the other waits for: the second
// pod's wait deadlocked the first's migration and left the schema dirty.
func TestTwoPodsMigrateAnEmptyDatabaseTogether(t *testing.T) {
	ownServer(t)
	store := testStore(t)
	if _, err := store.seed().Exec(`CREATE DATABASE two_pods`); err != nil {
		t.Fatal(err)
	}
	url := strings.Replace(store.databaseURL, "/platform_test?", "/two_pods?", 1)
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for pod := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			db, err := sql.Open("postgres", url)
			if err != nil {
				errs[pod] = err
				return
			}
			defer db.Close()
			_, errs[pod] = migrateDatabase(url, db)
		}()
	}
	wg.Wait()
	for pod, err := range errs {
		if err != nil {
			t.Errorf("pod %d: %v", pod, err)
		}
	}
	check, err := sql.Open("postgres", url)
	if err != nil {
		t.Fatal(err)
	}
	defer check.Close()
	var dirty bool
	if err := check.QueryRow(`SELECT dirty FROM schema_migrations`).Scan(&dirty); err != nil || dirty {
		t.Fatalf("schema dirty %v, %v", dirty, err)
	}
}
