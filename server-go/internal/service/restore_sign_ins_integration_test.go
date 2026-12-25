//go:build integration

package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-1292 on real engines: after a restore in place no app user's sign-in or one-time link is left and the API
// keys still work; a restore that puts the database back ends none.

func (a *accessReal) EndAppSignIns(ctx context.Context, inst *domain.DatabaseInstance) error {
	return a.svc.EndAppSignIns(ctx, inst)
}

const (
	twoSignIns = `INSERT INTO auth.refresh_tokens (token_hash, family_id, user_id, expiry_date)
		VALUES ('c000000000000000000000000000000000000000000000000000000000000001', '00000000-0000-4000-8000-000000000001', 1, '2036-01-01'),
		('c000000000000000000000000000000000000000000000000000000000000002', '00000000-0000-4000-8000-000000000002', 1, '2036-01-01');`
	oneLinkOfEach = `INSERT INTO auth.password_reset_tokens (token_hash, user_id, expires_at)
		VALUES ('c000000000000000000000000000000000000000000000000000000000000003', 1, '2036-01-01');
		INSERT INTO auth.email_verification_tokens (token_hash, user_id, expires_at)
		VALUES ('c000000000000000000000000000000000000000000000000000000000000004', 1, '2036-01-01');`
	noSignIns = `DELETE FROM auth.refresh_tokens; DELETE FROM auth.password_reset_tokens; DELETE FROM auth.email_verification_tokens;`
	endOne    = `UPDATE auth.refresh_tokens SET revoked = true WHERE token_hash = 'c000000000000000000000000000000000000000000000000000000000000001';`

	countLiveSignIns = `SELECT count(*) FROM auth.refresh_tokens WHERE revoked = false;`
	countAllSignIns  = `SELECT count(*) FROM auth.refresh_tokens;`
	countLinks       = `SELECT (SELECT count(*) FROM auth.password_reset_tokens) + (SELECT count(*) FROM auth.email_verification_tokens);`
)

func restoreEndsSignIns(ctx context.Context, t *testing.T, world *inPlaceWorld, restorer *InPlaceRestore,
	svc *ProvisioningService, cluster InPlaceCluster, db keyedDatabase) {
	t.Helper()
	project := func() *domain.DatabaseInstance {
		inst, err := world.instances.FindByProjectID(db.projectID)
		if err != nil {
			t.Fatal(err)
		}
		return inst
	}
	holds := func(when, query, want string) {
		t.Helper()
		if got := db.sql(query); got != want {
			t.Errorf("%s: %s = %s, want %s", when, query, got, want)
		}
	}
	backUp := func() string {
		id, err := cluster.TakeSafetyBackup(ctx, project())
		if err != nil {
			t.Fatalf("the backup to go back to: %v", err)
		}
		return id
	}
	restoreTo := func(backup string) error {
		return restorer.Restore(ctx, cluster, db.projectID, domain.RestoreRequest{BackupID: backup})
	}
	db.sql(noSignIns)
	db.sql(twoSignIns)
	db.sql(oneLinkOfEach)
	backup := backUp()
	db.sql(endOne)

	step := &accessReal{inPlaceWorld: world, svc: svc, failOnce: true, cameBack: func() {}}
	restorer.projects = step
	var failed *InPlaceRestoreError
	if err := restoreTo(backup); !errors.As(err, &failed) {
		t.Fatalf("a restore whose access step fails: %v", err)
	}
	holds("put back", countLiveSignIns, "1")
	holds("put back", countAllSignIns, "2")
	holds("put back", countLinks, "2")

	step.cameBack = func() {
		// The control: the backup brought the ended sign-in back, and nothing may use it yet.
		holds("before the step", countLiveSignIns, "2")
		db.turnsTheNetworkAway(t)
	}
	if err := restoreTo(backup); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	holds("restored", countAllSignIns, "0")
	holds("restored", countLinks, "0")
	holds("restored", db.live(1), "1")
	holds("restored", `SELECT count(*) FROM auth.users;`, "1")

	// A project that never used sign-in has none of the tables.
	db.sql(db.dropAuth)
	step.cameBack = func() {}
	if err := restoreTo(backUp()); err != nil {
		t.Fatalf("a restore with no sign-in tables: %v", err)
	}
}
