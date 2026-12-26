//go:build integration

package postgres

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/s3keys"
	"github.com/excalibase/provisioning-poc/internal/sites"
	"github.com/excalibase/provisioning-poc/internal/sshkeys"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// stamped is a request that authenticated userID now, before anything below runs.
func (p emailChangeProbe) stamped(userID string) context.Context {
	p.t.Helper()
	user, err := p.store.FindUserByID(context.Background(), userID)
	p.must(err)
	return credgen.With(context.Background(), user.ID, user.CredentialGeneration)
}

// undoNow confirms a change of userID's address and undoes it.
func (p emailChangeProbe) undoNow(userID string) *domain.StudioEmailRevert {
	p.t.Helper()
	return p.confirmAndUndo(userID)
}

func (p emailChangeProbe) orgOwnedBy(orgID, userID string) {
	p.t.Helper()
	ctx := context.Background()
	p.must(p.store.CreateOrg(ctx, &domain.Org{ID: orgID, Name: orgID, Slug: orgID, OwnerID: userID}))
}

func (p emailChangeProbe) member(orgID, userID string) bool {
	return p.count(`SELECT count(*) FROM org_members WHERE org_id = $1 AND user_id = $2`, orgID, userID) == 1
}

// A member who joined through an invite the mover sent stays out after the undo:
// accepting spends the invite, so dropping open invites alone would leave them in.
func TestUndo_RemovesMembersWhoJoinedThroughInvitesSentSinceTheRequest(t *testing.T) {
	p := newEmailChangeProbe(t)
	ctx := uncheckedCtx()
	for _, id := range []string{"thief", "colleague", "partner"} {
		p.must(p.store.CreateUser(ctx, &domain.User{ID: id, Username: id, Email: id + "@example.test", PasswordHash: "x", Role: "user", Active: true}))
	}
	p.orgOwnedBy("org-a", "mail-a")
	p.must(p.store.AddOrgMember(ctx, &domain.OrgMember{OrgID: "org-a", UserID: "mail-a", Role: domain.OrgRoleOwner, AddedBy: "mail-a"}))
	p.must(p.store.AddOrgMember(ctx, &domain.OrgMember{OrgID: "org-a", UserID: "partner", Role: domain.OrgRoleDeveloper, AddedBy: "partner"}))
	p.file(`INSERT INTO pending_invites (org_id, email, role, invited_by, token_hash, expires_at, created_at) VALUES ('org-a', 'colleague@example.test', 'developer', 'mail-a', 'inv-old', $1, $2)`,
		p.now.Add(24*time.Hour), p.now.Add(-domain.StudioSessionTTL-time.Hour))
	_, err := p.store.AcceptPendingInvite(ctx, "inv-old", "colleague", p.now)
	p.must(err)

	p.ask("mail-a", "mail-a-moved@example.test", "hash-mail-a")
	_, err = p.store.ConfirmStudioEmailChange(ctx, "mail-a", "hash-mail-a", "revert-mail-a", p.now)
	p.must(err)
	expires := domain.FlexTime{Time: p.now.Add(24 * time.Hour)}
	p.must(p.store.CreatePendingInvite(p.stamped("mail-a"), &domain.PendingInvite{OrgID: "org-a", Email: "thief@example.test", Role: domain.OrgRoleAdmin, InvitedBy: "mail-a", TokenHash: "inv-new", ExpiresAt: &expires}))
	_, err = p.store.AcceptPendingInvite(ctx, "inv-new", "thief", p.now.Add(time.Minute))
	p.must(err)

	undone, err := p.store.RevertStudioEmailChange(ctx, "revert-mail-a", "unusable", p.now.Add(time.Hour))
	p.must(err)
	if p.member("org-a", "thief") || undone.MembersRemoved != 1 {
		t.Fatalf("the member the mover invited stayed in after the undo: %+v", undone)
	}
	if !p.member("org-a", "colleague") || !p.member("org-a", "partner") {
		t.Fatal("the undo removed a member who joined before the request or not through an invite")
	}
}

// credentialMaker makes one credential for userID in the request ctx.
type credentialMaker struct {
	name string
	make func(p emailChangeProbe, ctx context.Context, userID string) error
}

func credentialMakers() []credentialMaker {
	in := func(d time.Duration) time.Time { return time.Now().Add(d) }
	return []credentialMaker{
		{"session", func(p emailChangeProbe, ctx context.Context, userID string) error {
			return p.store.CreateToken(ctx, &domain.AccessToken{TokenHash: "late-" + userID, TokenPrefix: "x", UserID: userID, Name: "t", Scopes: "session"})
		}},
		{"access key", func(p emailChangeProbe, ctx context.Context, userID string) error {
			return p.store.CreateAccessKeyCapped(ctx, &domain.AccessToken{TokenHash: "late-key-" + userID, TokenPrefix: "x", UserID: userID, Name: "k",
				KeyID: "EXCKALATE" + userID, SecretHash: "s"}, domain.MaxActiveAccessKeys)
		}},
		{"service account key", func(p emailChangeProbe, ctx context.Context, userID string) error {
			key, err := auth.GenerateServiceAccountKey()
			p.must(err)
			_, err = p.store.CreateServiceAccountKey(ctx, storage.ServiceAccountKeyDraft{OrgID: "org-" + userID, ServiceAccountID: "sa-" + userID,
				KeyID: key.KeyID, CreatedBy: userID, SecretHash: "h", ExpiresAt: in(time.Hour)})
			return err
		}},
		{"invite", func(p emailChangeProbe, ctx context.Context, userID string) error {
			expires := domain.FlexTime{Time: in(time.Hour)}
			return p.store.CreatePendingInvite(ctx, &domain.PendingInvite{OrgID: "org-" + userID, Email: "late@example.test", Role: "admin", InvitedBy: userID, TokenHash: "late-inv-" + userID, ExpiresAt: &expires})
		}},
		{"second step", func(p emailChangeProbe, ctx context.Context, userID string) error {
			return p.store.BeginStudioMFA(ctx, userID)
		}},
		{"provider sign-in", func(p emailChangeProbe, ctx context.Context, userID string) error {
			return p.store.LinkStudioIdentity(ctx, "github", "late-"+userID, userID, userID+"@example.test")
		}},
		{"ssh key", func(p emailChangeProbe, ctx context.Context, userID string) error {
			return sshkeys.NewPostgresStore(p.store.db, domain.DefaultSSHKeyLimits()).Create(ctx, &sshkeys.Key{ID: "sshk_late" + userID, UserID: userID, Name: "k",
				Algorithm: "ssh-ed25519", PublicKey: "AAAA" + userID, Fingerprint: "fp-" + userID, CreatedAt: time.Now()}, time.Now())
		}},
		{"pending ssh key", func(p emailChangeProbe, ctx context.Context, userID string) error {
			return sshkeys.NewPostgresStore(p.store.db, domain.DefaultSSHKeyLimits()).StorePending(ctx, sshkeys.PendingRecord{Hash: "pend-" + userID,
				Key:       sshkeys.Key{ID: "sshk_pend" + userID, UserID: userID, Name: "k", Algorithm: "ssh-ed25519", PublicKey: "BBBB", Fingerprint: "fpp-" + userID},
				CreatedAt: time.Now(), ConfirmBy: in(time.Hour)})
		}},
		{"storage key", func(p emailChangeProbe, ctx context.Context, userID string) error {
			return s3keys.NewPostgresStore(p.store.db).Create(ctx, &s3keys.Key{ID: "s3-late-" + userID, ProjectID: projectOf(userID), Name: "k",
				AccessKeyID: "AKLATE" + userID, Buckets: []string{}, CreatedBy: userID, CreatedAt: time.Now()}, 10)
		}},
		{"sdk key", func(p emailChangeProbe, ctx context.Context, userID string) error {
			return p.store.RecordSDKKeyMade(ctx, domain.SDKKeyMade{ProjectID: projectOf(userID), OrgSlug: "org-" + userID, KeyID: 41, CreatedBy: userID})
		}},
		{"site deploy token", func(p emailChangeProbe, ctx context.Context, userID string) error {
			return sites.NewPostgresStore(p.store.db).CreateDeployToken(ctx, &sites.DeployToken{ID: "dt-late-" + userID, SiteID: "site-" + userID, ProjectID: projectOf(userID),
				Name: "t", Prefix: "p", Hash: "late-dt-" + userID, CreatedBy: userID, CreatedAt: time.Now(), ExpiresAt: in(time.Hour)}, 10)
		}},
	}
}

// projectOf names userID's project in the shape projects.id must have.
func projectOf(userID string) string {
	return "prj-" + strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' {
			return r
		}
		return 'a'
	}, (userID + "aaaaaaaaaaaa")[:12])
}

// parentsFor files what each credential hangs from, so only the generation can refuse it.
func (p emailChangeProbe) parentsFor(userID string) {
	p.t.Helper()
	p.orgOwnedBy("org-"+userID, userID)
	p.must(p.store.AddOrgMember(uncheckedCtx(), &domain.OrgMember{OrgID: "org-" + userID, UserID: userID, Role: domain.OrgRoleOwner, AddedBy: userID}))
	p.file(`INSERT INTO service_accounts (id, org_id, name, created_by, created_at) VALUES ($1, $2, 'sa', $3, now())`, "sa-"+userID, "org-"+userID, userID)
	p.file(`INSERT INTO projects (id, org_id) VALUES ($1, $2)`, projectOf(userID), "org-"+userID)
	p.file(`INSERT INTO sites (id, project_id, name, hostname, created_by, created_at, updated_at, container_id) VALUES ($1, $2, $1, $1, $3, now(), now(), $2)`, "site-"+userID, projectOf(userID), userID)
}

// A request that authenticated before the undo committed makes nothing after it:
// the undo bumps the account's credential generation in its own commit.
func TestUndo_ARequestInFlightMakesNoCredentialAfterTheUndo(t *testing.T) {
	for _, maker := range credentialMakers() {
		t.Run(maker.name, func(t *testing.T) {
			p := newEmailChangeProbe(t)
			p.parentsFor("mail-a")
			inFlight := p.stamped("mail-a")
			p.undoNow("mail-a")
			if err := maker.make(p, inFlight, "mail-a"); !errors.Is(err, credgen.ErrStale) {
				t.Fatalf("a request that authenticated before the undo made a %s after it: err = %v", maker.name, err)
			}
		})
	}
}

// After the undo, a request that authenticates again makes credentials as before.
func TestUndo_AFreshRequestMakesCredentialsAgain(t *testing.T) {
	for _, maker := range credentialMakers() {
		t.Run(maker.name, func(t *testing.T) {
			p := newEmailChangeProbe(t)
			p.parentsFor("mail-a")
			p.undoNow("mail-a")
			if err := maker.make(p, p.stamped("mail-a"), "mail-a"); err != nil {
				t.Fatalf("a fresh request could not make a %s: %v", maker.name, err)
			}
		})
	}
}

// A credential made without the generation its request read is refused: no path
// can skip the check by not reading one.
func TestCredentialsNeedTheRequestsGeneration(t *testing.T) {
	for _, maker := range credentialMakers() {
		t.Run(maker.name, func(t *testing.T) {
			p := newEmailChangeProbe(t)
			p.parentsFor("mail-a")
			if err := maker.make(p, context.Background(), "mail-a"); !errors.Is(err, credgen.ErrUnstamped) {
				t.Fatalf("a %s was made with no generation: err = %v", maker.name, err)
			}
		})
	}
}

// The undo hands back every SDK key the account made, so the handler revokes each
// in excalibase-auth; another account's keys stay.
func TestUndo_HandsBackTheSDKKeysTheAccountMade(t *testing.T) {
	p := newEmailChangeProbe(t)
	for keyID, userID := range map[int64]string{1: "mail-a", 2: "mail-b"} {
		p.must(p.store.RecordSDKKeyMade(p.stamped(userID), domain.SDKKeyMade{ProjectID: "proj-1", OrgSlug: "acme", KeyID: keyID, CreatedBy: userID}))
	}
	p.must(p.store.RecordSDKKeyMade(p.stamped("mail-a"), domain.SDKKeyMade{ProjectID: "proj-2", OrgSlug: "acme", KeyID: 5, CreatedBy: "mail-a"}))
	undone := p.undoNow("mail-a")
	if len(undone.SDKKeys) != 2 || undone.SDKKeys[0].CreatedBy != "mail-a" || undone.SDKKeys[1].CreatedBy != "mail-a" {
		t.Fatalf("undo handed back %+v", undone.SDKKeys)
	}
	if p.count(`SELECT count(*) FROM sdk_keys_made WHERE created_by = 'mail-b'`) != 1 {
		t.Fatal("another account's SDK key record was taken")
	}
}

const (
	saActor      = "service-account:sa-1"
	saChildActor = "service-account:sa-2"
)

// keyServiceAccount files an active key of accountID made by maker.
func (p emailChangeProbe) keyServiceAccount(keyID, accountID, maker string) {
	p.t.Helper()
	p.file(`INSERT INTO service_account_keys (key_id, service_account_id, secret_hash, hash_alg, expires_at, created_by, created_at)
		VALUES ($1, $2, 'h', 'argon2id', now() + interval '1 day', $3, now())`, keyID, accountID, maker)
}

func (p emailChangeProbe) storageKeyBy(id, maker string) {
	p.t.Helper()
	p.file(`INSERT INTO storage_s3_keys (id, project_id, name, access_key_id, can_read, can_write, can_delete, created_by, created_at)
		VALUES ($1, 'proj-x', 'k', $1, true, true, true, $2, now())`, id, maker)
}

// A service account key the mover made lets the account make keys of its own,
// and keys for other accounts; the undo follows that chain and takes them all.
func TestUndo_TakesWhatServiceAccountsTheMoverKeyedMade(t *testing.T) {
	p := newEmailChangeProbe(t)
	p.keyServiceAccount("EXSKMOVER1", "sa-1", "mail-a")
	p.keyServiceAccount("EXSKCHILD1", "sa-2", saActor)
	p.keyServiceAccount("EXSKOTHER1", "sa-3", "mail-b")
	p.storageKeyBy("s3-by-sa-1", saActor)
	p.storageKeyBy("s3-by-sa-2", saChildActor)
	p.storageKeyBy("s3-by-sa-3", "service-account:sa-3")
	p.file(`INSERT INTO site_deploy_tokens (id, site_id, project_id, name, token_hash, token_prefix, created_by, created_at, expires_at, container_id)
		VALUES ('dt-by-sa-1', 'site-x', 'proj-x', 't', 'dt-by-sa-1', 'p', $1, now(), now() + interval '1 day', 'proj-x')`, saActor)

	p.undoNow("mail-a")
	if live := p.count(`SELECT count(*) FROM service_account_keys WHERE key_id IN ('EXSKMOVER1', 'EXSKCHILD1') AND status = 'active'`); live != 0 {
		t.Fatalf("%d service account keys in the mover's chain stayed active", live)
	}
	if left := p.count(`SELECT count(*) FROM storage_s3_keys WHERE id IN ('s3-by-sa-1', 's3-by-sa-2')`) + p.count(`SELECT count(*) FROM site_deploy_tokens WHERE id = 'dt-by-sa-1'`); left != 0 {
		t.Fatalf("%d keys made by service accounts the mover keyed survived", left)
	}
	if p.count(`SELECT count(*) FROM storage_s3_keys WHERE id = 's3-by-sa-3'`) != 1 || p.count(`SELECT count(*) FROM service_account_keys WHERE key_id = 'EXSKOTHER1' AND status = 'active'`) != 1 {
		t.Fatal("the undo took what a service account keyed by another account made")
	}
}

// A service account makes credentials with the key it signed in with, and none
// once an undo revoked that key, even in a request that was already in flight.
func TestServiceAccountCredentialsHangOnTheKeyItSignedInWith(t *testing.T) {
	p := newEmailChangeProbe(t)
	p.parentsFor("mail-a")
	p.keyServiceAccount("EXSKMOVER1", "sa-1", "mail-a")
	inFlight := credgen.WithServiceKey(context.Background(), saActor, "EXSKMOVER1")
	// Of what a service account can make, only an SDK key has no foreign key to users.
	record := func(keyID int64) error {
		return p.store.RecordSDKKeyMade(inFlight, domain.SDKKeyMade{ProjectID: projectOf("mail-a"), OrgSlug: "acme", KeyID: keyID, CreatedBy: saActor})
	}
	p.must(record(1))
	undone := p.undoNow("mail-a")
	if len(undone.SDKKeys) != 1 || undone.SDKKeys[0].CreatedBy != saActor {
		t.Fatalf("the undo did not hand back the SDK key the service account made: %+v", undone.SDKKeys)
	}
	if err := record(2); !errors.Is(err, credgen.ErrStale) {
		t.Fatalf("a service account made a key with a revoked key: err = %v", err)
	}
}

// uncheckedCtx is a context for tests of other stores, which make credentials outside any request.
func uncheckedCtx() context.Context { return credgen.Unchecked(context.Background()) }
