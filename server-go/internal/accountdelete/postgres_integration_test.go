//go:build integration

package accountdelete_test

import (
	"context"
	"database/sql"
	"errors"
	"github.com/excalibase/provisioning-poc/internal/credgen"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/s3keys"
	"github.com/excalibase/provisioning-poc/internal/sites"
	"github.com/excalibase/provisioning-poc/internal/sshkeys"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
)

// baseTime is the app's clock; the grace a cancel checks runs on the database's, so it starts from today.
var baseTime = time.Now().UTC().Truncate(time.Second)

// dueNowSQL ends a deletion's grace by the database's clock, which the purge reads.
const dueNowSQL = `UPDATE account_deletions SET due_at = now() - interval '1 second' WHERE user_id = $1`

const (
	alice     = "u-alice"
	bob       = "u-bob"
	carol     = "u-carol"
	orgSolo   = "org-solo"
	orgTeam   = "org-team"
	projSolo  = "proj-solo"
	projTeam  = "proj-team"
	ownerRole = "owner"
)

type world struct {
	t     *testing.T
	pg    *postgres.Store
	db    *sql.DB
	store *accountdelete.PostgresStore
}

func newWorld(t *testing.T) *world {
	t.Helper()
	pg := pgstore.New(t)
	store := accountdelete.NewPostgresStore(pg.DB())
	store.SetOwnerGrant(postgres.GrantOrgOwnerInTx)
	return &world{t: t, pg: pg, db: pg.DB(), store: store}
}

func (w *world) exec(query string, args ...any) {
	w.t.Helper()
	if _, err := w.db.Exec(query, args...); err != nil {
		w.t.Fatalf("%s: %v", query, err)
	}
}

func (w *world) count(query string, args ...any) int {
	w.t.Helper()
	var n int
	if err := w.db.QueryRow(query, args...).Scan(&n); err != nil {
		w.t.Fatalf("%s: %v", query, err)
	}
	return n
}

func (w *world) user(id, role string) {
	w.t.Helper()
	if err := w.pg.CreateUser(context.Background(), &domain.User{ID: id, Username: id, Email: id + "@example.test",
		PasswordHash: "x", Role: role, Active: true}); err != nil {
		w.t.Fatalf("create user %s: %v", id, err)
	}
}

func (w *world) org(id, owner string, members map[string]string) {
	w.t.Helper()
	ctx := context.Background()
	if err := w.pg.CreateOrg(ctx, &domain.Org{ID: id, Name: id, Slug: id, Tier: "free", OwnerID: owner}); err != nil {
		w.t.Fatalf("create org %s: %v", id, err)
	}
	w.exec(`INSERT INTO org_members (org_id, user_id, role) VALUES ($1, $2, 'owner')`, id, owner)
	for member, role := range members {
		w.exec(`INSERT INTO org_members (org_id, user_id, role) VALUES ($1, $2, $3)`, id, member, role)
	}
}

func (w *world) project(id, org string) {
	w.t.Helper()
	if err := w.pg.Create(&domain.DatabaseInstance{ProjectID: id, OrgID: org, Status: string(domain.StatusActive), DBType: domain.PostgreSQL}); err != nil {
		w.t.Fatalf("create project %s: %v", id, err)
	}
}

func (w *world) token(hash, user, scopes string) {
	w.t.Helper()
	if err := w.pg.CreateToken(credgen.Unchecked(context.Background()), &domain.AccessToken{TokenHash: hash, TokenPrefix: "exc_", UserID: user, Name: hash, Scopes: scopes}); err != nil {
		w.t.Fatalf("create token: %v", err)
	}
}

func (w *world) sshKey(user, fingerprint string) string {
	w.t.Helper()
	id, err := sshkeys.NewID()
	if err != nil {
		w.t.Fatal(err)
	}
	store := sshkeys.NewPostgresStore(w.db, domain.DefaultSSHKeyLimits())
	key := &sshkeys.Key{ID: id, UserID: user, Name: "laptop", Algorithm: "ssh-ed25519", PublicKey: "AAAA" + fingerprint,
		Fingerprint: fingerprint, CreatedAt: baseTime}
	if err := store.Create(credgen.Unchecked(context.Background()), key, baseTime); err != nil {
		w.t.Fatalf("create ssh key: %v", err)
	}
	return id
}

func (w *world) s3Key(id, project, accessKeyID, maker string) {
	w.t.Helper()
	store := s3keys.NewPostgresStore(w.db)
	key := &s3keys.Key{ID: id, ProjectID: project, Name: id, AccessKeyID: accessKeyID, CreatedBy: maker, CreatedAt: baseTime,
		Buckets: []string{}, Permissions: s3keys.Permissions{Read: true}}
	if err := store.Create(credgen.Unchecked(context.Background()), key, 10); err != nil {
		w.t.Fatalf("create s3 key: %v", err)
	}
}

func (w *world) deployToken(siteID, project, tokenID, maker string) {
	w.t.Helper()
	ctx := credgen.Unchecked(context.Background())
	store := sites.NewPostgresStore(w.db)
	if w.count(`SELECT count(*) FROM sites WHERE id = $1`, siteID) == 0 {
		site := &sites.Site{ID: siteID, ProjectID: project, Name: siteID, Hostname: siteID + ".example.app", Kind: "static",
			CreatedBy: bob, CreatedAt: baseTime, UpdatedAt: baseTime}
		if err := store.Create(ctx, site, 5, 0); err != nil {
			w.t.Fatalf("create site: %v", err)
		}
	}
	token := &sites.DeployToken{ID: tokenID, SiteID: siteID, ProjectID: project, Name: tokenID, Prefix: "exd_", Hash: "hash-" + tokenID,
		CreatedBy: maker, CreatedAt: baseTime, ExpiresAt: baseTime.Add(24 * time.Hour)}
	if err := store.CreateDeployToken(ctx, token, 10); err != nil {
		w.t.Fatalf("create deploy token: %v", err)
	}
}

func (w *world) serviceAccountKey(org, account, keyID, maker string) {
	w.t.Helper()
	w.exec(`INSERT INTO service_accounts (id, org_id, name, created_by) VALUES ($1, $2, $3, $4) ON CONFLICT (id) DO NOTHING`,
		account, org, "ci-"+account[3:], maker)
	w.exec(`INSERT INTO service_account_keys (key_id, service_account_id, name, secret_hash, hash_alg, expires_at, created_by)
		VALUES ($1, $2, 'ci', 'h', 'sha256', $3, $4)`, keyID, account, baseTime.Add(24*time.Hour), maker)
}

// seedTeam is alice owning a solo org with one project, a member of bob's team org where she made keys,
// and carol, who has nothing to do with the deletion but holds the same kinds of credentials.
func seedTeam(w *world) {
	w.user(alice, "user")
	w.user(bob, "user")
	w.user(carol, "user")
	w.org(orgSolo, alice, nil)
	w.org(orgTeam, bob, map[string]string{alice: "developer", carol: "developer"})
	w.project(projSolo, orgSolo)
	w.project(projTeam, orgTeam)

	w.token("tok-alice-session", alice, "session")
	w.token("tok-alice-pat", alice, "read")
	w.token("tok-carol-session", carol, "session")
	w.sshKey(alice, "SHA256:alice")
	w.sshKey(carol, "SHA256:carol")
	w.s3Key("s3-alice", projTeam, "EXS3ALICEALICEALICE1", alice)
	w.s3Key("s3-carol", projTeam, "EXS3CAROLCAROLCAROL1", carol)
	w.deployToken("site-team", projTeam, "sdt-alice", alice)
	w.deployToken("site-team", projTeam, "sdt-carol", carol)
	w.serviceAccountKey(orgTeam, "sa-team", "EXSKALICE", alice)
	w.serviceAccountKey(orgTeam, "sa-team", "EXSKCAROL", carol)
	w.exec(`INSERT INTO pending_invites (org_id, email, role, invited_by, token_hash, expires_at) VALUES ($1, 'x@example.test', 'developer', $2, 'th-x', now() + interval '1 day')`, orgTeam, alice)
	w.exec(`INSERT INTO pending_invites (org_id, email, role, invited_by, token_hash, expires_at) VALUES ($1, 'y@example.test', 'developer', $2, 'th-y', now() + interval '1 day')`, orgTeam, carol)
	w.exec(`INSERT INTO site_git_grants (user_id, provider, installation_id, account, repository_id, repository, default_branch, private, verified_at)
		VALUES ($1, 'github', 1, 'alice', 1, 'alice/site', 'main', false, now())`, alice)

	// What outlives the account.
	w.exec(`INSERT INTO audit_log (user_id, action, resource) VALUES ($1, 'login', 'user')`, alice)
	w.exec(`INSERT INTO credit_grant_claims (claim_kind, claim_value, user_id, org_id) VALUES ('email', $1, $2, $3)`,
		alice+"@example.test", alice, orgSolo)
	w.exec(`INSERT INTO abuse_org_closures (user_id, org_id) VALUES ($1, 'org-old')`, alice)
}

func selfRequest(now time.Time) accountdelete.Request {
	return accountdelete.Request{UserID: alice, RequestedBy: accountdelete.RequestedBySelf, Now: now,
		DueAt: now.Add(accountdelete.GracePeriod), CancelHash: accountdelete.HashToken("cancel-token"), RefuseSuspended: true}
}

func keyIDs(keys []accountdelete.Key) map[string]string {
	out := map[string]string{}
	for _, key := range keys {
		out[key.ID] = key.Kind
	}
	return out
}

type countCheck struct {
	query string
	want  int
}

func (w *world) expect(label string, checks []countCheck) {
	w.t.Helper()
	for _, check := range checks {
		if got := w.count(check.query); got != check.want {
			w.t.Errorf("%s: %s = %d, want %d", label, check.query, got, check.want)
		}
	}
}

var aliceKeys = map[string]string{"s3-alice": accountdelete.KeyS3, "sdt-alice": accountdelete.KeySiteDeploy, "EXSKALICE": accountdelete.KeyServiceAccount}

func sameKeys(got map[string]string) bool {
	if len(got) != len(aliceKeys) {
		return false
	}
	for id, kind := range aliceKeys {
		if got[id] != kind {
			return false
		}
	}
	return true
}

func checkPreview(t *testing.T, preview *accountdelete.Holdings) {
	t.Helper()
	if solo := preview.SoloOrgs(); len(solo) != 1 || solo[0].ID != orgSolo || len(preview.SharedOrgs()) != 0 {
		t.Fatalf("solo %+v of orgs %+v", solo, preview.Orgs)
	}
	if len(preview.Projects) != 1 || preview.Projects[0].ID != projSolo {
		t.Fatalf("projects %+v", preview.Projects)
	}
	if got := keyIDs(preview.Keys); !sameKeys(got) {
		t.Fatalf("preview keys %v, want %v", got, aliceKeys)
	}
}

func checkRevoked(t *testing.T, revoked *accountdelete.Revoked) {
	t.Helper()
	if revoked.Email != alice+"@example.test" || revoked.Sessions != 2 || revoked.SSHKeys != 1 {
		t.Fatalf("revoked %+v", revoked)
	}
	if got := keyIDs(revoked.Keys); !sameKeys(got) {
		t.Fatalf("revoked keys %v, want what the preview listed", got)
	}
	if len(revoked.Scheduled) != 1 || revoked.Scheduled[0] != projSolo {
		t.Fatalf("scheduled %v", revoked.Scheduled)
	}
	if owners := revoked.OrgOwners[orgTeam]; len(owners) != 1 || owners[0] != bob+"@example.test" || revoked.OrgNames[orgTeam] != orgTeam {
		t.Fatalf("team owners %v names %v", revoked.OrgOwners, revoked.OrgNames)
	}
}

// Every credential of alice is dead at once; carol's are untouched.
var afterRequest = []countCheck{
	{`SELECT count(*) FROM users WHERE id = 'u-alice' AND active`, 0},
	{`SELECT count(*) FROM access_tokens WHERE user_id = 'u-alice'`, 0},
	{`SELECT count(*) FROM ssh_keys WHERE user_id = 'u-alice' AND revoked_at IS NULL`, 0},
	{`SELECT count(*) FROM storage_s3_keys WHERE created_by = 'u-alice'`, 0},
	{`SELECT count(*) FROM site_deploy_tokens WHERE created_by = 'u-alice'`, 0},
	{`SELECT count(*) FROM service_account_keys WHERE created_by = 'u-alice' AND status = 'active'`, 0},
	{`SELECT count(*) FROM pending_invites WHERE invited_by = 'u-alice'`, 0},
	{`SELECT count(*) FROM access_tokens WHERE user_id = 'u-carol'`, 1},
	{`SELECT count(*) FROM ssh_keys WHERE user_id = 'u-carol' AND revoked_at IS NULL`, 1},
	{`SELECT count(*) FROM storage_s3_keys WHERE created_by = 'u-carol'`, 1},
	{`SELECT count(*) FROM site_deploy_tokens WHERE created_by = 'u-carol'`, 1},
	{`SELECT count(*) FROM service_account_keys WHERE created_by = 'u-carol' AND status = 'active'`, 1},
	{`SELECT count(*) FROM pending_invites WHERE invited_by = 'u-carol'`, 1},
}

// The account and its solo org are gone; what outlives it, and everyone else's, stays.
var afterPurge = []countCheck{
	{`SELECT count(*) FROM users WHERE id = 'u-alice'`, 0},
	{`SELECT count(*) FROM orgs WHERE id = 'org-solo'`, 0},
	{`SELECT count(*) FROM ssh_keys WHERE user_id = 'u-alice' AND revoked_at IS NULL`, 0},
	{`SELECT count(*) FROM site_git_grants WHERE user_id = 'u-alice'`, 0},
	{`SELECT count(*) FROM account_deletions WHERE user_id = 'u-alice'`, 0},
	{`SELECT count(*) FROM audit_log WHERE user_id = 'u-alice'`, 1},
	{`SELECT count(*) FROM credit_grant_claims WHERE user_id = 'u-alice'`, 1},
	{`SELECT count(*) FROM abuse_org_closures WHERE user_id = 'u-alice'`, 1},
	{`SELECT count(*) FROM orgs WHERE id = 'org-team' AND owner_id = 'u-bob'`, 1},
	{`SELECT count(*) FROM org_members WHERE org_id = 'org-team'`, 2},
	{`SELECT count(*) FROM database_instances WHERE project_id = 'proj-team'`, 1},
	{`SELECT count(*) FROM users WHERE id IN ('u-bob', 'u-carol') AND active`, 2},
	{`SELECT count(*) FROM ssh_keys WHERE user_id = 'u-carol' AND revoked_at IS NULL`, 1},
}

func TestPostgres_RequestRevokesNowAndPurgeRemovesWhatThePreviewListed(t *testing.T) {
	w := newWorld(t)
	seedTeam(w)
	ctx := context.Background()
	preview, err := w.store.DeletionHoldings(ctx, alice)
	if err != nil {
		t.Fatal(err)
	}
	checkPreview(t, preview)
	revoked, err := w.store.RequestDeletion(ctx, selfRequest(baseTime))
	if err != nil {
		t.Fatal(err)
	}
	checkRevoked(t, revoked)
	w.expect("after the request", afterRequest)
	if _, err := w.store.RequestDeletion(ctx, selfRequest(baseTime)); !errors.Is(err, accountdelete.ErrAlreadyPending) {
		t.Fatalf("second request: %v", err)
	}
	if _, err := w.store.PurgeAccount(ctx, alice); !errors.Is(err, accountdelete.ErrNotDue) {
		t.Fatalf("purge inside the grace period: %v", err)
	}
	w.exec(dueNowSQL, alice)
	if _, err := w.store.PurgeAccount(ctx, alice); !errors.Is(err, accountdelete.ErrProjectsRemain) {
		t.Fatalf("purge while a project remains: %v", err)
	}
	if err := w.pg.Delete(projSolo); err != nil {
		t.Fatal(err)
	}
	purged, err := w.store.PurgeAccount(ctx, alice)
	if err != nil {
		t.Fatal(err)
	}
	if purged.Email != alice+"@example.test" || len(purged.Orgs) != 1 || purged.Orgs[0] != preview.SoloOrgs()[0].ID {
		t.Fatalf("purged %+v, want exactly the solo org the preview listed", purged)
	}
	w.expect("after the purge", afterPurge)
	if _, err := w.store.PurgeAccount(ctx, alice); !errors.Is(err, accountdelete.ErrNotDue) {
		t.Fatalf("a second purge: %v", err)
	}
}

func TestPostgres_OrgsWithOtherMembersBlock(t *testing.T) {
	cases := []struct {
		name    string
		members map[string]string
	}{
		{"shared with a second owner", map[string]string{bob: ownerRole}},
		{"sole owner with a member", map[string]string{bob: "viewer"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld(t)
			w.user(alice, "user")
			w.user(bob, "user")
			w.org(orgTeam, alice, c.members)
			w.token("tok-alice", alice, "session")
			_, err := w.store.RequestDeletion(context.Background(), selfRequest(baseTime))
			var shared *accountdelete.SharedOrgsError
			if !errors.As(err, &shared) || len(shared.Orgs) != 1 || shared.Orgs[0].ID != orgTeam {
				t.Fatalf("got %v", err)
			}
			if w.count(`SELECT count(*) FROM users WHERE id = 'u-alice' AND active`) != 1 ||
				w.count(`SELECT count(*) FROM access_tokens WHERE user_id = 'u-alice'`) != 1 ||
				w.count(`SELECT count(*) FROM account_deletions`) != 0 {
				t.Fatal("a refused request changed the account")
			}
		})
	}
}

func TestPostgres_SuspendedRefusedForSelfButNotAdmin(t *testing.T) {
	w := newWorld(t)
	w.user(alice, "user")
	w.org(orgSolo, alice, nil)
	w.exec(`INSERT INTO abuse_suspensions (user_id, email, reason) VALUES ($1, $2, 'abuse')`, alice, alice+"@example.test")
	ctx := context.Background()
	if _, err := w.store.RequestDeletion(ctx, selfRequest(baseTime)); !errors.Is(err, accountdelete.ErrSuspended) {
		t.Fatalf("self request of a suspended account: %v", err)
	}
	admin := accountdelete.Request{UserID: alice, RequestedBy: "admin-1", Now: baseTime, DueAt: baseTime}
	if _, err := w.store.RequestDeletion(ctx, admin); err != nil {
		t.Fatalf("admin delete of a suspended account: %v", err)
	}
	if _, err := w.store.PurgeAccount(ctx, alice); err != nil {
		t.Fatalf("admin purge: %v", err)
	}
	if w.count(`SELECT count(*) FROM abuse_suspensions WHERE user_id = 'u-alice'`) != 1 {
		t.Fatal("the abuse record went with the account")
	}
}

// The admin delete answered 500 for every org owner and every member who had sent an invite (EXC-989).
func TestPostgres_AdminDeleteOfAnOrgOwnerSucceeds(t *testing.T) {
	w := newWorld(t)
	w.user(alice, "user")
	w.user(bob, "user")
	w.org(orgSolo, alice, nil)
	w.org(orgTeam, bob, map[string]string{alice: "admin"})
	w.exec(`INSERT INTO pending_invites (org_id, email, role, invited_by, token_hash, expires_at) VALUES ($1, 'x@example.test', 'developer', $2, 'th-x', now() + interval '1 day')`, orgTeam, alice)
	ctx := context.Background()
	if _, err := w.store.RequestDeletion(ctx, accountdelete.Request{UserID: alice, RequestedBy: "admin-1", Now: baseTime, DueAt: baseTime}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.store.PurgeAccount(ctx, alice); err != nil {
		t.Fatal(err)
	}
	if w.count(`SELECT count(*) FROM users WHERE id = 'u-alice'`) != 0 || w.count(`SELECT count(*) FROM orgs WHERE id = 'org-team'`) != 1 {
		t.Fatal("the account should be gone and the team org kept")
	}
}

func TestPostgres_LastPlatformAdminRefused(t *testing.T) {
	w := newWorld(t)
	w.user(alice, "platform_admin")
	ctx := context.Background()
	if _, err := w.store.RequestDeletion(ctx, selfRequest(baseTime)); !errors.Is(err, accountdelete.ErrLastAdmin) {
		t.Fatalf("got %v", err)
	}
	w.user(bob, "platform_admin")
	if _, err := w.store.RequestDeletion(ctx, selfRequest(baseTime)); err != nil {
		t.Fatalf("with a second admin: %v", err)
	}
}

func TestPostgres_CancelInsideGraceRestores(t *testing.T) {
	w := newWorld(t)
	seedTeam(w)
	ctx := context.Background()
	if _, err := w.store.RequestDeletion(ctx, selfRequest(baseTime)); err != nil {
		t.Fatal(err)
	}
	if _, err := w.store.CancelDeletion(ctx, accountdelete.HashToken("wrong"), baseTime); !errors.Is(err, accountdelete.ErrTokenInvalid) {
		t.Fatalf("wrong token: %v", err)
	}
	// The database's clock ends the grace, as it does for the project sweep's claim: an app clock behind it
	// does not let a cancel through once the deletion is due.
	appClockBehind := time.Now().Add(-time.Hour)
	w.exec(`UPDATE account_deletions SET due_at = now() - interval '1 second' WHERE user_id = $1`, alice)
	if _, err := w.store.CancelDeletion(ctx, accountdelete.HashToken("cancel-token"), appClockBehind); !errors.Is(err, accountdelete.ErrTokenInvalid) {
		t.Fatalf("cancel past the due time by the database's clock: %v", err)
	}
	w.exec(`UPDATE account_deletions SET due_at = now() + interval '1 minute' WHERE user_id = $1`, alice)
	cancelled, err := w.store.CancelDeletion(ctx, accountdelete.HashToken("cancel-token"), appClockBehind)
	if err != nil {
		t.Fatal(err)
	}
	if cancelled.UserID != alice || len(cancelled.Queued) != 0 {
		t.Fatalf("cancelled %+v, want nothing queued before any schedule", cancelled)
	}
	if w.count(`SELECT count(*) FROM users WHERE id = 'u-alice' AND active`) != 1 || w.count(`SELECT count(*) FROM account_deletions WHERE status = 'restoring'`) != 1 {
		t.Fatal("the cancel did not switch the account on and keep the deletion restoring")
	}
	if ended, err := w.store.EndRestore(ctx, alice, nil); err != nil || !ended || w.count(`SELECT count(*) FROM account_deletions`) != 0 {
		t.Fatalf("finish the cancel: %v", err)
	}
	if w.count(`SELECT count(*) FROM access_tokens WHERE user_id = 'u-alice'`) != 0 {
		t.Fatal("a cancel brought a revoked credential back")
	}
	if _, err := w.store.CancelDeletion(ctx, accountdelete.HashToken("cancel-token"), baseTime); !errors.Is(err, accountdelete.ErrTokenInvalid) {
		t.Fatalf("a spent token: %v", err)
	}
}

func TestPostgres_CancelOfASuspendedAccountRefused(t *testing.T) {
	w := newWorld(t)
	w.user(alice, "user")
	ctx := context.Background()
	if _, err := w.store.RequestDeletion(ctx, selfRequest(baseTime)); err != nil {
		t.Fatal(err)
	}
	w.exec(`INSERT INTO abuse_suspensions (user_id, email, reason) VALUES ($1, $2, 'abuse')`, alice, alice+"@example.test")
	if _, err := w.store.CancelDeletion(ctx, accountdelete.HashToken("cancel-token"), baseTime); !errors.Is(err, accountdelete.ErrSuspended) {
		t.Fatalf("got %v", err)
	}
	if w.count(`SELECT count(*) FROM users WHERE id = 'u-alice' AND active`) != 0 {
		t.Fatal("a suspended account was switched back on")
	}
}

func TestPostgres_PasswordlessRequestSpendsTheConfirmation(t *testing.T) {
	w := newWorld(t)
	w.user(alice, "user")
	ctx := context.Background()
	if err := w.store.SaveDeletionConfirm(ctx, alice, accountdelete.HashToken("confirm"), baseTime.Add(accountdelete.ConfirmWindow), false); err != nil {
		t.Fatal(err)
	}
	wrong := selfRequest(baseTime)
	wrong.ConfirmHash = accountdelete.HashToken("other")
	if _, err := w.store.RequestDeletion(ctx, wrong); !errors.Is(err, accountdelete.ErrTokenInvalid) {
		t.Fatalf("wrong confirmation: %v", err)
	}
	late := selfRequest(baseTime.Add(accountdelete.ConfirmWindow))
	late.ConfirmHash = accountdelete.HashToken("confirm")
	if _, err := w.store.RequestDeletion(ctx, late); !errors.Is(err, accountdelete.ErrTokenInvalid) {
		t.Fatalf("expired confirmation: %v", err)
	}
	right := selfRequest(baseTime)
	right.ConfirmHash = accountdelete.HashToken("confirm")
	if _, err := w.store.RequestDeletion(ctx, right); err != nil {
		t.Fatal(err)
	}
	if w.count(`SELECT count(*) FROM account_deletions WHERE status = 'pending' AND confirm_hash IS NULL`) != 1 {
		t.Fatal("the confirmation was not spent")
	}
	if err := w.store.SaveDeletionConfirm(ctx, alice, accountdelete.HashToken("again"), baseTime, false); !errors.Is(err, accountdelete.ErrAlreadyPending) {
		t.Fatalf("a confirmation over a pending deletion: %v", err)
	}
}

func TestPostgres_PurgeWaitsWhenASoloOrgGainedAMember(t *testing.T) {
	w := newWorld(t)
	w.user(alice, "user")
	w.user(bob, "user")
	w.org(orgSolo, alice, nil)
	ctx := context.Background()
	if _, err := w.store.RequestDeletion(ctx, selfRequest(baseTime)); err != nil {
		t.Fatal(err)
	}
	w.exec(`INSERT INTO org_members (org_id, user_id, role) VALUES ($1, $2, 'developer')`, orgSolo, bob)
	w.exec(dueNowSQL, alice)
	if _, err := w.store.PurgeAccount(ctx, alice); !errors.Is(err, accountdelete.ErrOrgShared) {
		t.Fatalf("got %v", err)
	}
	pending, err := w.store.PendingDeletions(ctx)
	if err != nil || len(pending) != 1 || pending[0].UserID != alice {
		t.Fatalf("pending %+v %v", pending, err)
	}
}

// A plain user delete revokes the account's SSH keys in place (000193), so the bastion's key pull carries the removal.
func TestPostgres_UserDeleteRemovesSSHKeys(t *testing.T) {
	w := newWorld(t)
	w.user(alice, "user")
	w.user(carol, "user")
	w.sshKey(alice, "SHA256:alice")
	w.sshKey(carol, "SHA256:carol")
	if err := w.pg.DeleteUser(context.Background(), alice); err != nil {
		t.Fatal(err)
	}
	if w.count(`SELECT count(*) FROM ssh_keys WHERE user_id = 'u-alice' AND revoked_at IS NULL`) != 0 || w.count(`SELECT count(*) FROM ssh_keys WHERE user_id = 'u-alice' AND revoked_at IS NOT NULL`) != 1 || w.count(`SELECT count(*) FROM ssh_keys WHERE user_id = 'u-carol' AND revoked_at IS NULL`) != 1 {
		t.Fatal("the ssh keys did not go with exactly their account")
	}
}

// A project the deletion cannot schedule would hold the purge for good: an empty container, and one a
// database delete left behind. The request refuses it up front and the preview names it.
func TestPostgres_RequestRefusesAProjectItCannotSchedule(t *testing.T) {
	cases := []struct{ name, insert string }{
		{"empty container", `INSERT INTO projects (id, org_id, owner_id, name) VALUES ('prj-aaaaaaaaaaaa', $1, $2, 'empty')`},
		{"container its databases left", `INSERT INTO projects (id, org_id, owner_id, name, status, native, deleted_at) VALUES ('prj-aaaaaaaaaaaa', $1, $2, 'kept', 'DELETED', FALSE, now())`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { checkRefusesUnscheduled(t, c.insert) })
	}
}

func checkRefusesUnscheduled(t *testing.T, insert string) {
	w := newWorld(t)
	w.user(alice, "user")
	w.org(orgSolo, alice, nil)
	w.project(projSolo, orgSolo)
	w.exec(insert, orgSolo, alice)
	ctx := context.Background()
	preview, err := w.store.DeletionHoldings(ctx, alice)
	if err != nil {
		t.Fatal(err)
	}
	if len(preview.Unscheduled) != 1 || preview.Unscheduled[0].ID != "prj-aaaaaaaaaaaa" {
		t.Fatalf("preview unscheduled %+v", preview.Unscheduled)
	}
	_, err = w.store.RequestDeletion(ctx, selfRequest(baseTime))
	var blocked *accountdelete.UnscheduledProjectsError
	if !errors.As(err, &blocked) || len(blocked.Projects) != 1 || blocked.Projects[0].ID != "prj-aaaaaaaaaaaa" {
		t.Fatalf("got %v", err)
	}
	if w.count(`SELECT count(*) FROM account_deletions`) != 0 || w.count(`SELECT count(*) FROM users WHERE id = 'u-alice' AND active`) != 1 {
		t.Fatal("a refused request changed the account")
	}
}

// A project the user had already deleted, or whose delete is still stopping it, is not the request's to schedule.
func TestPostgres_RequestSchedulesOnlyProjectsNotAlreadyGoing(t *testing.T) {
	w := newWorld(t)
	w.user(alice, "user")
	w.org(orgSolo, alice, nil)
	w.project(projSolo, orgSolo)
	w.project("proj-gone", orgSolo)
	w.project("proj-dying", orgSolo)
	w.project("proj-stopping", orgSolo)
	w.project("proj-idle", orgSolo)
	w.exec(`UPDATE database_instances SET status = 'PENDING_DELETION' WHERE project_id = 'proj-gone'`)
	w.exec(`UPDATE database_instances SET status = 'DELETING' WHERE project_id = 'proj-dying'`)
	w.exec(`UPDATE database_instances SET status = 'PAUSING', pause_reason = 'deletion' WHERE project_id = 'proj-stopping'`)
	w.exec(`UPDATE database_instances SET status = 'PAUSED', pause_reason = 'idle_7d' WHERE project_id = 'proj-idle'`)
	revoked, err := w.store.RequestDeletion(context.Background(), selfRequest(baseTime))
	if err != nil {
		t.Fatal(err)
	}
	if len(revoked.Scheduled) != 2 || revoked.Scheduled[0] != "proj-idle" || revoked.Scheduled[1] != projSolo {
		t.Fatalf("scheduled %v, want only the live and the idle-paused project", revoked.Scheduled)
	}
}

// A container left in a solo org after the request holds the purge, read before the org delete is tried:
// the org trigger's refusal is left for a restore into the org, and says so.
func TestPostgres_PurgeWaitsForAContainer(t *testing.T) {
	w := newWorld(t)
	w.user(alice, "user")
	w.org(orgSolo, alice, nil)
	ctx := context.Background()
	if _, err := w.store.RequestDeletion(ctx, selfRequest(baseTime)); err != nil {
		t.Fatal(err)
	}
	w.exec(`INSERT INTO projects (id, org_id, owner_id, name) VALUES ('prj-bbbbbbbbbbbb', $1, $2, 'late')`, orgSolo, alice)
	w.exec(dueNowSQL, alice)
	_, err := w.store.PurgeAccount(ctx, alice)
	if !errors.Is(err, accountdelete.ErrProjectsRemain) || errors.Is(err, accountdelete.ErrRestoreRunning) {
		t.Fatalf("got %v, want the projects-remain wait read up front", err)
	}
	if w.count(`SELECT count(*) FROM users WHERE id = 'u-alice'`) != 1 {
		t.Fatal("the account went while a container remained")
	}
}

// A restore into a new project of the org holds the purge too; only the org trigger sees it.
func TestPostgres_PurgeWaitsForARestoreIntoTheOrg(t *testing.T) {
	w := newWorld(t)
	w.user(alice, "user")
	w.org(orgSolo, alice, nil)
	ctx := context.Background()
	if _, err := w.store.RequestDeletion(ctx, selfRequest(baseTime)); err != nil {
		t.Fatal(err)
	}
	w.exec(`INSERT INTO restore_jobs (id, source_project_id, new_project_id, status, mode, org_id) VALUES ('rj-1', 'proj-old', 'proj-new', 'RUNNING', 'new_project', $1)`, orgSolo)
	w.exec(dueNowSQL, alice)
	if _, err := w.store.PurgeAccount(ctx, alice); !errors.Is(err, accountdelete.ErrRestoreRunning) {
		t.Fatalf("got %v", err)
	}
	if w.count(`SELECT count(*) FROM users WHERE id = 'u-alice'`) != 1 {
		t.Fatal("the account went while a restore into its org ran")
	}
}

// An undo of a change of address could not stop a deletion the mover asked for: the cancel link went to the new address (EXC-988).
func TestPostgres_SelfDeletionWaitsForAnOpenEmailUndo(t *testing.T) {
	w := newWorld(t)
	w.user(alice, "user")
	w.exec(`INSERT INTO studio_email_changes (user_id, old_email, new_email, token_hash, revert_hash, requested_at, expires_at, confirmed_at, revert_expires_at)
		VALUES ($1, 'old@example.test', $2, 'confirm-hash', 'revert-hash', $3, $4, $3, $5)`,
		alice, alice+"@example.test", baseTime.Add(-time.Hour), baseTime, baseTime.Add(72*time.Hour))
	ctx := context.Background()
	if _, err := w.store.RequestDeletion(ctx, selfRequest(baseTime)); !errors.Is(err, accountdelete.ErrEmailUndoOpen) {
		t.Fatalf("self request while the undo is open: %v", err)
	}
	if err := w.store.SaveDeletionConfirm(ctx, alice, accountdelete.HashToken("confirm"), baseTime.Add(accountdelete.ConfirmWindow), false); !errors.Is(err, accountdelete.ErrEmailUndoOpen) {
		t.Fatalf("confirmation while the undo is open: %v", err)
	}
	if w.count(`SELECT count(*) FROM users WHERE id = 'u-alice' AND active`) != 1 {
		t.Fatal("the refused request switched the account off")
	}
	if _, err := w.store.RequestDeletion(ctx, selfRequest(baseTime.Add(73*time.Hour))); err != nil {
		t.Fatalf("self request after the undo window: %v", err)
	}
}

func TestPostgres_AdminDeletionDoesNotWaitForAnEmailUndo(t *testing.T) {
	w := newWorld(t)
	w.user(alice, "user")
	w.exec(`INSERT INTO studio_email_changes (user_id, old_email, new_email, token_hash, revert_hash, requested_at, expires_at, confirmed_at, revert_expires_at)
		VALUES ($1, 'old@example.test', $2, 'confirm-hash', 'revert-hash', $3, $4, $3, $5)`,
		alice, alice+"@example.test", baseTime.Add(-time.Hour), baseTime, baseTime.Add(72*time.Hour))
	admin := accountdelete.Request{UserID: alice, RequestedBy: "admin-1", Now: baseTime, DueAt: baseTime}
	if _, err := w.store.RequestDeletion(context.Background(), admin); err != nil {
		t.Fatalf("admin delete during an open undo: %v", err)
	}
}
