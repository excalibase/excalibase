//go:build integration

package postgres

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

const keyedActor = "service-account:sa-x"
const madeKeyActor = "service-account:sa-svc-maker"

// startUndo runs the undo of mail-a's change in the background and returns what it will report.
func (p emailChangeProbe) startUndo() <-chan error {
	done := make(chan error, 1)
	go func() {
		_, err := p.store.RevertStudioEmailChange(uncheckedCtx(), "revert-mail-a", "unusable", p.now.Add(time.Hour))
		done <- err
	}()
	return done
}

func (p emailChangeProbe) madeBy(maker string) int {
	return p.count(`SELECT count(*) FROM access_tokens WHERE root_maker = $1`, maker)
}

// A write that signed in with the mover's token T holds T and has inserted its token, but not committed, when the
// undo starts. The undo must wait for it and then take what it made: a delete that only re-checks T would miss the row.
func TestUndo_AWriteHoldingTheMoversTokenIsTakenWhenItCommitsAfterTheUndoStarts(t *testing.T) {
	p := newEmailChangeProbe(t)
	p.serviceUser(makerService)
	p.tokenFor(p.asCaller("mail-a", makerService), "mover-token", makerService)
	p.moveAddress("mail-a")

	signedIn := credgen.WithMadeByToken(p.stamped(makerService), "mail-a", "mover-token")
	writer, err := p.store.db.BeginTx(uncheckedCtx(), nil)
	p.must(err)
	defer func() { _ = writer.Rollback() }()
	p.must(insertToken(signedIn, writer, &domain.AccessToken{TokenHash: "made-while-held", TokenPrefix: "x", UserID: makerService, Name: "t", Scopes: "read"}))

	undone := p.startUndo()
	waitForLockWaiters(t, p.store, 1)
	p.must(writer.Commit())
	if err := <-undone; err != nil {
		t.Fatalf("the undo failed: %v", err)
	}
	if got := p.madeBy("mail-a"); got != 0 {
		t.Fatalf("%d tokens made through the mover's token survived the undo", got)
	}
}

// A service account keyed by the mover makes a token with that key while the undo starts: the undo waits on the
// key, and takes the token once the write commits, instead of deleting tokens first and revoking the key after.
func TestUndo_AWriteHoldingAKeyOfAKeyedServiceAccountIsTakenWhenItCommitsAfterTheUndoStarts(t *testing.T) {
	p := newEmailChangeProbe(t)
	p.serviceUser(makerService)
	p.keyServiceAccount("EXSKHELD01", "sa-x", "mail-a")
	p.moveAddress("mail-a")

	owner, err := p.store.FindUserByID(uncheckedCtx(), makerService)
	p.must(err)
	keyed := credgen.With(credgen.WithServiceKey(context.Background(), keyedActor, "EXSKHELD01"), owner.ID, owner.CredentialGeneration)
	writer, err := p.store.db.BeginTx(uncheckedCtx(), nil)
	p.must(err)
	defer func() { _ = writer.Rollback() }()
	p.must(insertToken(keyed, writer, &domain.AccessToken{TokenHash: "made-by-keyed", TokenPrefix: "x", UserID: makerService, Name: "t", Scopes: "read"}))

	undone := p.startUndo()
	waitForLockWaiters(t, p.store, 1)
	p.must(writer.Commit())
	if err := <-undone; err != nil {
		t.Fatalf("the undo failed: %v", err)
	}
	if got := p.madeBy(keyedActor); got != 0 {
		t.Fatalf("%d tokens made by the keyed service account survived the undo", got)
	}
}

// A legacy rotation reads the old token, which carries the mover as its maker, then the undo commits and deletes it:
// the replacement must be refused, not stored with the mover as its maker and left alive.
func TestRotation_AReplacementOfATokenTheUndoDeletedIsRefused(t *testing.T) {
	p := newEmailChangeProbe(t)
	p.serviceUser(makerService)
	p.tokenFor(p.asCaller("mail-a", makerService), "old-legacy", makerService)
	p.moveAddress("mail-a")
	p.file(`INSERT INTO studio_mfa_challenges (token_hash, user_id, expires_at) VALUES ('held-challenge', 'mail-a', now() + interval '1 hour')`)

	held, err := p.store.db.BeginTx(uncheckedCtx(), nil)
	p.must(err)
	defer func() { _ = held.Rollback() }()
	_, err = held.Exec(`SELECT 1 FROM studio_mfa_challenges WHERE token_hash = 'held-challenge' FOR UPDATE`)
	p.must(err)
	undone := p.startUndo()
	waitForLockWaiters(t, p.store, 1)

	rotating := credgen.WithReplaced(credgen.WithMadeBy(p.stamped(makerService), "mail-a"), "old-legacy")
	written := make(chan error, 1)
	go func() {
		written <- p.store.CreateToken(rotating, &domain.AccessToken{TokenHash: "replacement", TokenPrefix: "x", UserID: makerService, Name: "t", Scopes: "read"})
	}()
	waitForLockWaiters(t, p.store, 2)
	p.must(held.Commit())
	if err := <-undone; err != nil {
		t.Fatalf("the undo failed: %v", err)
	}
	if err := <-written; !errors.Is(err, credgen.ErrStale) {
		t.Fatalf("the replacement of a deleted token returned %v, want ErrStale", err)
	}
	if got := p.madeBy("mail-a"); got != 0 {
		t.Fatalf("%d tokens answering to the mover survived the undo", got)
	}
}

// Control: with the old token alive the same rotation succeeds and the replacement answers to the mover.
func TestRotation_AReplacementOfALiveTokenIsStored(t *testing.T) {
	p := newEmailChangeProbe(t)
	p.serviceUser(makerService)
	p.tokenFor(p.asCaller("mail-a", makerService), "old-legacy", makerService)
	rotating := credgen.WithReplaced(credgen.WithMadeBy(p.stamped(makerService), "mail-a"), "old-legacy")
	p.must(p.store.CreateToken(rotating, &domain.AccessToken{TokenHash: "replacement", TokenPrefix: "x", UserID: makerService, Name: "t", Scopes: "read"}))
	if got := p.tokenMaker("replacement"); got != "mail-a" {
		t.Fatalf("the replacement records maker %q, want mail-a", got)
	}
}

// A write signed in with the mover's token T makes a key K while the undo starts: the undo's first key lock cannot see K.
// A second write then signs in with K and holds it; the undo, held up on another token, must lock K and take the token
// that write makes, not revoke K after the token delete has already looked.
func TestUndo_AKeyMadeDuringTheUndoAndATokenMadeThroughItAreBothTaken(t *testing.T) {
	p := newEmailChangeProbe(t)
	p.serviceUser(makerService)
	p.parentsFor(makerService)
	p.tokenFor(p.asCaller("mail-a", makerService), "mover-token", makerService)
	p.tokenFor(p.asCaller("mail-a", makerService), "other-mover-token", makerService)
	p.moveAddress("mail-a")

	blocker, err := p.store.db.BeginTx(uncheckedCtx(), nil)
	p.must(err)
	defer func() { _ = blocker.Rollback() }()
	_, err = blocker.Exec(`SELECT 1 FROM access_tokens WHERE token_hash = 'other-mover-token' FOR UPDATE`)
	p.must(err)

	signedIn := credgen.WithMadeByToken(p.stamped(makerService), "mail-a", "mover-token")
	maker, err := p.store.db.BeginTx(uncheckedCtx(), nil)
	p.must(err)
	defer func() { _ = maker.Rollback() }()
	p.must(credgen.Hold(signedIn, maker, makerService))
	_, err = maker.Exec(`INSERT INTO service_account_keys (key_id, service_account_id, secret_hash, hash_alg, expires_at, created_by, created_at, root_maker)
		VALUES ('EXSKMADE01', 'sa-svc-maker', 'h', 'argon2id', now() + interval '1 day', $1, now(), 'mail-a')`, makerService)
	p.must(err)

	undone := p.startUndo()
	waitForLockWaiters(t, p.store, 1)
	p.must(maker.Commit())

	owner, err := p.store.FindUserByID(uncheckedCtx(), makerService)
	p.must(err)
	keyed := credgen.With(credgen.WithServiceKey(context.Background(), madeKeyActor, "EXSKMADE01"), owner.ID, owner.CredentialGeneration)
	writer, err := p.store.db.BeginTx(uncheckedCtx(), nil)
	p.must(err)
	defer func() { _ = writer.Rollback() }()
	p.must(insertToken(keyed, writer, &domain.AccessToken{TokenHash: "made-by-new-key", TokenPrefix: "x", UserID: makerService, Name: "t", Scopes: "read"}))

	p.must(blocker.Commit())
	waitForLockWaiters(t, p.store, 1)
	p.must(writer.Commit())
	if err := <-undone; err != nil {
		t.Fatalf("the undo failed: %v", err)
	}
	if got := p.madeBy(madeKeyActor); got != 0 {
		t.Fatalf("%d tokens made through a key made during the undo survived it", got)
	}
	if got := p.count(`SELECT count(*) FROM service_account_keys WHERE key_id = 'EXSKMADE01' AND status = 'active'`); got != 0 {
		t.Fatalf("the key made during the undo is still active")
	}
}
