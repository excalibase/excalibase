//go:build integration

package postgres

import (
	"testing"
	"time"
)

// The way back keeps the number: the note outside stays too, and without it the next release would stop the queue.
func TestTheWayBackOfTheRoutesKeepsTheNumber(t *testing.T) {
	ownServer(t)
	store := dueStore(t)
	if _, err := store.db.Exec(`SELECT setval('route_number', 500); UPDATE route_noted SET number = 500;
		INSERT INTO due_work (kind, project_id, due_at, route) VALUES ('project', 'p', now(), 'delete'), ('backup', 'p', now(), '')`); err != nil {
		t.Fatal(err)
	}
	if err := store.migrateTo(223); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := store.db.QueryRow(`SELECT count(*) FROM due_work`).Scan(&left); err != nil || left != 1 {
		t.Errorf("%d rows after the way back, %v", left, err)
	}
	const held = `SELECT count(*) FROM information_schema.columns WHERE table_name = 'due_work' AND column_name = 'on_hold'`
	var columns int
	if err := store.db.QueryRow(held).Scan(&columns); err != nil || columns != 0 {
		t.Errorf("the hold is left after the way back: %d, %v", columns, err)
	}
	// a row of the release before, and one of a customer's suspension
	if _, err := store.db.Exec(`INSERT INTO due_work (kind, project_id, due_at) VALUES ('account_close', 'u', now())`); err != nil {
		t.Fatal(err)
	}
	if err := store.migrateToLatest(); err != nil {
		t.Fatal(err)
	}
	if got := claimOne(t, store, "a", time.Now().Add(time.Minute)); len(got) != 2 {
		t.Errorf("rows from before that can still be claimed: %+v", got)
	}
	r := routeTest{store, t}
	r.mustStart("pause", "p", "o")
	if got := r.claimed("b#1", 8); len(got) != 1 || got[0].ProjectID != "p" {
		t.Errorf("the routes see %+v", got)
	}
	last, noted, err := store.Numbers(t.Context())
	if err != nil || last <= 500 || noted != 500 {
		t.Errorf("last %d, noted %d, %v", last, noted, err)
	}
}
