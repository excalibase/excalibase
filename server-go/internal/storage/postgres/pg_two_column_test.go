//go:build integration

package postgres

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/credgen"
)

// throughTheMoversToken is a request of the service account that signed in with a token mail-a made.
func (p emailChangeProbe) throughTheMoversToken(actor string) context.Context {
	return credgen.WithMadeBy(p.stamped(actor), "mail-a")
}

func (p emailChangeProbe) makeVia(ctx context.Context, kind, actor string) error {
	if kind == "log drain" {
		drain := newTestDrain("ld-"+actor, projectOf(actor))
		drain.CreatedBy, drain.CreatedAt, drain.UpdatedAt = actor, time.Now(), time.Now()
		return p.store.CreateLogDrain(ctx, drain, 3)
	}
	for _, maker := range credentialMakers() {
		if maker.name == kind {
			return maker.make(p, ctx, actor)
		}
	}
	p.t.Fatalf("no maker named %q", kind)
	return nil
}

// created_by stays the account that acted: deleting that account still ends what it made through a token
// another person made, and deleting the person who made the token takes nothing the account made.
func TestAccountDeletion_StillEndsWhatTheAccountMadeThroughADelegatedToken(t *testing.T) {
	p := newEmailChangeProbe(t)
	p.serviceUser(makerService)
	p.parentsFor(makerService)
	seedDatabaseRow(t, p.store, projectOf(makerService))
	via := p.throughTheMoversToken(makerService)
	for _, kind := range []string{"storage key", "site deploy token", "service account key"} {
		p.must(p.makeVia(via, kind, makerService))
	}
	live := func() int {
		return p.count(`SELECT count(*) FROM storage_s3_keys WHERE id = $1`, "s3-late-"+makerService) +
			p.count(`SELECT count(*) FROM site_deploy_tokens WHERE id = $1`, "dt-late-"+makerService) +
			p.count(`SELECT count(*) FROM service_account_keys WHERE service_account_id = $1 AND status = 'active'`, "sa-"+makerService)
	}
	if got := live(); got != 3 {
		t.Fatalf("%d of 3 credentials made, want 3", got)
	}
	p.must(p.store.DeleteUser(uncheckedCtx(), "mail-a"))
	if got := live(); got != 3 {
		t.Fatalf("deleting the person who made the token took %d of the account's 3 credentials", 3-got)
	}
	p.file(`UPDATE orgs SET owner_id = 'mail-b' WHERE id = $1`, "org-"+makerService)
	p.file(`UPDATE service_accounts SET created_by = 'mail-b' WHERE id = $1`, "sa-"+makerService)
	p.file(`UPDATE sites SET created_by = 'mail-b' WHERE id = $1`, "site-"+makerService)
	p.must(p.store.DeleteUser(uncheckedCtx(), makerService))
	if got := live(); got != 0 {
		t.Fatalf("%d credentials the account made through a delegated token outlived the account", got)
	}
}

// A token stays valid after the person who made it is deleted; the account that signs in with it can still
// make keys, as nothing points at the person.
func TestAServiceAccountWhoseTokensMakerWasDeletedCanStillMakeKeys(t *testing.T) {
	p := newEmailChangeProbe(t)
	p.serviceUser(makerService)
	p.parentsFor(makerService)
	seedDatabaseRow(t, p.store, projectOf(makerService))
	p.must(p.store.DeleteUser(uncheckedCtx(), "mail-a"))
	via := p.throughTheMoversToken(makerService)
	for _, kind := range []string{"storage key", "site deploy token", "service account key", "sdk key"} {
		if err := p.makeVia(via, kind, makerService); err != nil {
			t.Fatalf("a %s made through a token whose maker is gone: %v", kind, err)
		}
	}
}

// The undo takes a credential made through the mover's token by the root maker, whoever acted.
func TestUndo_TakesWhatWasMadeThroughTheMoversTokenByTheRootMaker(t *testing.T) {
	p := newEmailChangeProbe(t)
	p.serviceUser(makerService)
	p.parentsFor(makerService)
	seedDatabaseRow(t, p.store, projectOf(makerService))
	via := p.throughTheMoversToken(makerService)
	for _, kind := range []string{"storage key", "site deploy token", "service account key", "sdk key"} {
		p.must(p.makeVia(via, kind, makerService))
	}
	p.undoNow("mail-a")
	if got := p.count(`SELECT count(*) FROM storage_s3_keys WHERE root_maker = 'mail-a'`) +
		p.count(`SELECT count(*) FROM site_deploy_tokens WHERE root_maker = 'mail-a'`) +
		p.count(`SELECT count(*) FROM service_account_keys WHERE root_maker = 'mail-a' AND status = 'active'`) +
		p.count(`SELECT count(*) FROM sdk_keys_made WHERE root_maker = 'mail-a' AND revoke_pending_at IS NULL`); got != 0 {
		t.Fatalf("%d credentials made through the mover's token survived the undo", got)
	}
}

// The request signed in with the mover's token T is in flight while the undo deletes T and has not committed.
// The write waits for the undo and finds T gone: nothing it makes outlives the undo.
func TestUndo_ARequestSignedInWithTheMoversTokenMakesNothingAfterItsDeletion(t *testing.T) {
	kinds := []string{"session", "access key", "service account key", "storage key", "sdk key", "site deploy token", "log drain"}
	for _, kind := range kinds {
		t.Run(kind, func(t *testing.T) {
			p := newEmailChangeProbe(t)
			p.serviceUser(makerService)
			p.parentsFor(makerService)
			seedDatabaseRow(t, p.store, projectOf(makerService))
			p.tokenFor(p.asCaller("mail-a", makerService), "mover-token", makerService)
			p.file(`INSERT INTO studio_mfa_challenges (token_hash, user_id, expires_at) VALUES ('held-challenge', 'mail-a', now() + interval '1 hour')`)
			p.moveAddress("mail-a")

			// The undo's last statement waits on this row, after it deleted the token and what the token made.
			held, err := p.store.db.BeginTx(uncheckedCtx(), nil)
			p.must(err)
			defer func() { _ = held.Rollback() }()
			_, err = held.Exec(`SELECT 1 FROM studio_mfa_challenges WHERE token_hash = 'held-challenge' FOR UPDATE`)
			p.must(err)
			undone := make(chan error, 1)
			go func() {
				_, err := p.store.RevertStudioEmailChange(uncheckedCtx(), "revert-mail-a", "unusable", p.now.Add(time.Hour))
				undone <- err
			}()
			waitForLockWaiters(t, p.store, 1)

			signedIn := credgen.WithMadeByToken(p.stamped(makerService), "mail-a", "mover-token")
			written := make(chan error, 1)
			go func() { written <- p.makeVia(signedIn, kind, makerService) }()
			waitForLockWaiters(t, p.store, 2)
			p.must(held.Commit())

			if err := <-undone; err != nil {
				t.Fatalf("the undo failed: %v", err)
			}
			if err := <-written; !errors.Is(err, credgen.ErrStale) {
				t.Fatalf("the write made through the deleted token returned %v, want ErrStale", err)
			}
			if got := p.count(`SELECT count(*) FROM access_tokens WHERE root_maker = 'mail-a'`) +
				p.count(`SELECT count(*) FROM storage_s3_keys WHERE root_maker = 'mail-a'`) +
				p.count(`SELECT count(*) FROM site_deploy_tokens WHERE root_maker = 'mail-a'`) +
				p.count(`SELECT count(*) FROM service_account_keys WHERE root_maker = 'mail-a' AND status = 'active'`) +
				p.count(`SELECT count(*) FROM sdk_keys_made WHERE root_maker = 'mail-a' AND revoke_pending_at IS NULL`) +
				p.count(`SELECT count(*) FROM log_drains WHERE root_maker = 'mail-a'`); got != 0 {
				t.Fatalf("%d credentials made through the mover's token survived the undo", got)
			}
		})
	}
}
