//go:build integration

package postgres

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// A credential records the person whose session started the chain. An account that signs in with its own
// token, or one another admin made, answers for what it makes; an account signed in with a token the mover
// made answers to the mover, and the undo takes what it made.
func TestUndo_TakesOnlyWhatWasMadeThroughATokenTheMoverMade(t *testing.T) {
	p := newEmailChangeProbe(t)
	p.serviceUser(makerService)
	p.serviceUser("svc-child")
	p.tokenFor(p.asCaller("mail-a", makerService), "mover-token-for-s", makerService)
	p.tokenFor(p.asCaller("mail-b", makerService), "other-admin-token-for-s", makerService)

	child, err := p.store.FindUserByID(uncheckedCtx(), "svc-child")
	p.must(err)
	madeFor := func(signedInCtx context.Context) context.Context {
		return credgen.With(signedInCtx, child.ID, child.CredentialGeneration)
	}
	own := p.stamped(makerService)
	p.tokenFor(madeFor(own), "via-own-token", "svc-child")
	p.tokenFor(madeFor(credgen.WithMadeBy(own, "mail-b")), "via-other-admin-token", "svc-child")
	p.tokenFor(madeFor(credgen.WithMadeBy(own, "mail-a")), "via-mover-token", "svc-child")

	p.undoNow("mail-a")
	if p.tokenCount("via-mover-token") != 0 || p.tokenCount("mover-token-for-s") != 0 {
		t.Fatal("a token made through a token the mover made survived the undo")
	}
	for _, kept := range []string{"via-own-token", "via-other-admin-token", "other-admin-token-for-s"} {
		if p.tokenCount(kept) != 1 {
			t.Fatalf("the undo took %q, which the mover did not start", kept)
		}
	}
}

// The undo does not follow an account the mover once made a token for into everything that account made.
func TestUndo_DoesNotSpreadThroughAnAccountTheMoverOnceMadeATokenFor(t *testing.T) {
	p := newEmailChangeProbe(t)
	p.serviceUser(makerService)
	p.serviceUser("svc-child")
	p.tokenFor(p.asCaller("mail-a", makerService), "mover-token-for-s", makerService)
	p.file(`UPDATE access_tokens SET expires_at = now() - interval '1 hour' WHERE token_hash = $1`, "mover-token-for-s")
	p.tokenFor(p.asCaller(makerService, "svc-child"), "s-made-for-child", "svc-child")
	p.tokenFor(p.asCaller("svc-child", "mail-b"), "child-made-for-b", "mail-b")
	p.tokenFor(p.asCaller("mail-b", "svc-child"), "b-made-for-child", "svc-child")

	p.undoNow("mail-a")
	for _, kept := range []string{"s-made-for-child", "child-made-for-b", "b-made-for-child"} {
		if p.tokenCount(kept) != 1 {
			t.Fatalf("the undo took %q, which no token of the mover's started", kept)
		}
	}
}

// Rotating while signed in with a token the mover made keeps the mover as the maker, even when the key
// rotated was made by another admin.
func TestUndo_ARotationThroughATokenTheMoverMadeIsTheMovers(t *testing.T) {
	p := newEmailChangeProbe(t)
	p.serviceUser(makerService)
	key := newKeyRow(t, makerService, time.Now().Add(24*time.Hour))
	key.TokenHash = "other-admin-key"
	p.must(p.store.CreateAccessKeyCapped(p.asCaller("mail-b", makerService), key, domain.MaxActiveAccessKeys))

	rotated := newKeyRow(t, makerService, time.Now().Add(24*time.Hour))
	viaMoverToken := credgen.WithMadeBy(p.stamped(makerService), "mail-a")
	_, err := p.store.RotateAccessKey(viaMoverToken, key.KeyID, rotated, 0, domain.MaxActiveAccessKeys)
	p.must(err)
	if got := p.tokenMaker(rotated.TokenHash); got != "mail-a" {
		t.Fatalf("a key rotated through the mover's token records maker %q, want mail-a", got)
	}
	p.undoNow("mail-a")
	if p.tokenCount(rotated.TokenHash) != 0 {
		t.Fatal("a key rotated through a token the mover made survived the undo")
	}
}

// Everything else an account makes while signed in with a token the mover made is the mover's too; the same
// made through another admin's token or the account's own stays.
func TestUndo_TakesTheOtherCredentialsMadeThroughATokenTheMoverMade(t *testing.T) {
	p := newEmailChangeProbe(t)
	p.serviceUser(makerService)
	p.serviceUser("svc-two")
	for _, id := range []string{makerService, "svc-two"} {
		p.parentsFor(id)
		seedDatabaseRow(t, p.store, projectOf(id))
	}
	makeAll := func(actor string, signedIn context.Context) {
		for _, maker := range credentialMakers() {
			switch maker.name {
			case "service account key", "storage key", "sdk key", "site deploy token":
				p.must(maker.make(p, signedIn, actor))
			}
		}
		drain := newTestDrain("ld-"+actor, projectOf(actor))
		drain.CreatedBy, drain.CreatedAt, drain.UpdatedAt = actor, time.Now(), time.Now()
		p.must(p.store.CreateLogDrain(signedIn, drain, 3))
	}
	makeAll(makerService, credgen.WithMadeBy(p.stamped(makerService), "mail-a"))
	makeAll("svc-two", credgen.WithMadeBy(p.stamped("svc-two"), "mail-b"))

	undone := p.undoNow("mail-a")
	live := func(actor string) int {
		return p.count(`SELECT count(*) FROM service_account_keys WHERE service_account_id = $1 AND status = 'active'`, "sa-"+actor) +
			p.count(`SELECT count(*) FROM storage_s3_keys WHERE id = $1`, "s3-late-"+actor) +
			p.count(`SELECT count(*) FROM site_deploy_tokens WHERE id = $1`, "dt-late-"+actor) +
			p.count(`SELECT count(*) FROM log_drains WHERE id = $1`, "ld-"+actor) +
			p.count(`SELECT count(*) FROM sdk_keys_made WHERE project_id = $1 AND revoke_pending_at IS NULL`, projectOf(actor))
	}
	if got := live(makerService); got != 0 {
		t.Fatalf("%d credentials made through a token the mover made survived the undo", got)
	}
	if got := live("svc-two"); got != 5 {
		t.Fatalf("%d of 5 credentials made through another admin's token stayed, the undo took the rest", got)
	}
	if len(undone.SDKKeys) != 1 {
		t.Fatalf("the undo handed back %d SDK keys, want the 1 the mover's token made", len(undone.SDKKeys))
	}
}
