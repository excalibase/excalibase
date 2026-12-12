//go:build integration

package postgres

import (
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// userDeleteRace is a write by the person, or about them, that starts while a delete of the person holds their row.
type userDeleteRace struct {
	name string
	// prepare stores what the write needs before the delete starts, and returns the write.
	prepare func(env *iamEnv, dev, policyID string) func() error
	// gone is whether an error is the write refused because the person is gone.
	gone func(err error) bool
}

func userDeleteRaces() []userDeleteRace {
	anyError := func(err error) bool { return err != nil }
	return []userDeleteRace{
		{"mint", func(env *iamEnv, dev, policyID string) func() error {
			fresh := freshPolicyKey(env.t, dev, policyID)
			return func() error { return env.store.CreateAccessKeyCapped(env.ctx(), fresh, domain.MaxActiveAccessKeys) }
		}, anyError},
		{"rotate", func(env *iamEnv, dev, policyID string) func() error {
			old, fresh := env.policyKey(dev, policyID), freshPolicyKey(env.t, dev, policyID)
			return func() error {
				_, err := env.store.RotateAccessKey(env.ctx(), old.KeyID, fresh, time.Hour, domain.MaxActiveAccessKeys)
				return err
			}
		}, func(err error) bool { return errors.Is(err, storage.ErrAccessKeyNotRotatable) }},
		{"attach", func(env *iamEnv, dev, _ string) func() error {
			return func() error { return env.attach(dev, managedOf("ViewerAccess"), iam.ScopeAll) }
		}, anyError},
	}
}

func backendsWaitingOnLock(store *Store) bool {
	var waiting int
	err := store.db.QueryRow(`SELECT count(*) FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND datname = current_database()`).Scan(&waiting)
	return err == nil && waiting > 0
}

// EXC-981: deleting a person revokes nothing at commit, since their keys go with them, so it never waits on the
// membership lock a mint, rotation or attach of theirs holds while it waits on the person's row. Any deadlock fails.
func TestDeletingAUserBesideTheirKeyWriteNeverDeadlocks(t *testing.T) {
	for _, race := range userDeleteRaces() {
		t.Run(race.name, func(t *testing.T) { runUserDeleteRace(t, race) })
	}
}

func runUserDeleteRace(t *testing.T, race userDeleteRace) {
	env := newIAMEnv(t)
	dev := env.member("dev-del", domain.OrgRoleDeveloper)
	policyID := env.policy("deploy-only", false)
	if attached := env.countOf(`SELECT count(*) FROM iam_attachments WHERE user_id = $1`, dev); attached == 0 {
		t.Fatal("the person must hold an attachment so the delete queues the revoke")
	}
	write := race.prepare(env, dev, policyID)

	tx, err := env.store.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`DELETE FROM users WHERE id = $1`, dev); err != nil {
		t.Fatal(err)
	}
	written := make(chan error, 1)
	go func() { written <- write() }()
	waitUntil(t, "the write to queue behind the delete", func() bool {
		return backendsWaitingOnLock(env.store) || len(written) > 0
	})

	requireClean(t, "the user delete", tx.Commit())
	err = <-written
	if isDeadlock(err) {
		t.Fatalf("the %s was a deadlock victim: %v", race.name, err)
	}
	if err != nil && !race.gone(err) {
		t.Fatalf("the %s failed for another reason than the person being gone: %v", race.name, err)
	}
	if left := env.countOf(`SELECT count(*) FROM access_tokens WHERE user_id = $1`, dev); left != 0 {
		t.Fatalf("%d keys of the deleted person are left", left)
	}
}

// countOf runs a count query with one argument.
func (e *iamEnv) countOf(query, arg string) int {
	e.t.Helper()
	var n int
	if err := e.store.db.QueryRow(query, arg).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}
