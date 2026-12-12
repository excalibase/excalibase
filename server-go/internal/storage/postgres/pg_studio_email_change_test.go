//go:build integration

package postgres

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

type emailChangeProbe struct {
	t     *testing.T
	store *Store
	now   time.Time
}

func newEmailChangeProbe(t *testing.T) emailChangeProbe {
	t.Helper()
	p := emailChangeProbe{t: t, store: testStore(t), now: time.Now().UTC().Truncate(time.Second)}
	for _, id := range []string{"mail-a", "mail-b"} {
		p.must(p.store.CreateUser(credgen.Unchecked(context.Background()), &domain.User{ID: id, Username: id, Email: id + "@example.test", PasswordHash: "x", Role: "user", Active: true}))
	}
	return p
}

func (p emailChangeProbe) must(err error) {
	p.t.Helper()
	if err != nil {
		p.t.Fatal(err)
	}
}

func (p emailChangeProbe) ask(userID, newEmail, tokenHash string) {
	p.t.Helper()
	p.must(p.store.CreateStudioEmailChange(credgen.Unchecked(context.Background()), &domain.StudioEmailChange{
		UserID: userID, OldEmail: userID + "@example.test", NewEmail: newEmail, RequestedAt: p.now, ExpiresAt: p.now.Add(domain.StudioEmailChangeTTL),
	}, tokenHash))
}

func (p emailChangeProbe) email(userID string) string {
	p.t.Helper()
	user, err := p.store.FindUserByID(credgen.Unchecked(context.Background()), userID)
	p.must(err)
	return user.Email
}

func TestStudioEmailChange_OneOpenChangePerAccountAndCancel(t *testing.T) {
	p := newEmailChangeProbe(t)
	p.ask("mail-a", "first@example.test", "hash-1")
	p.ask("mail-a", "second@example.test", "hash-2")
	pending, err := p.store.PendingStudioEmailChange(credgen.Unchecked(context.Background()), "mail-a", p.now)
	p.must(err)
	if pending == nil || pending.NewEmail != "second@example.test" {
		t.Fatalf("pending = %+v", pending)
	}
	if _, err := p.store.ConfirmStudioEmailChange(credgen.Unchecked(context.Background()), "mail-a", "hash-1", "revert-1", p.now); !errors.Is(err, storage.ErrStudioEmailChangeInvalid) {
		t.Fatalf("a replaced link still works: %v", err)
	}
	if expired, err := p.store.PendingStudioEmailChange(credgen.Unchecked(context.Background()), "mail-a", p.now.Add(2*time.Hour)); err != nil || expired != nil {
		t.Fatalf("an expired change is pending: %+v %v", expired, err)
	}
	cancelled, err := p.store.CancelStudioEmailChange(credgen.Unchecked(context.Background()), "mail-a")
	if err != nil || !cancelled {
		t.Fatalf("cancel = %v %v", cancelled, err)
	}
	if again, err := p.store.CancelStudioEmailChange(credgen.Unchecked(context.Background()), "mail-a"); err != nil || again {
		t.Fatalf("second cancel = %v %v", again, err)
	}
	if _, err := p.store.ConfirmStudioEmailChange(credgen.Unchecked(context.Background()), "mail-a", "hash-2", "revert-2", p.now); !errors.Is(err, storage.ErrStudioEmailChangeInvalid) {
		t.Fatalf("a cancelled link still works: %v", err)
	}
}

// The link belongs to the account that asked: another account cannot spend it,
// and trying does not spend it either.
func TestStudioEmailChange_ConfirmIsBoundToTheAskingAccount(t *testing.T) {
	p := newEmailChangeProbe(t)
	p.ask("mail-a", "victim@example.test", "hash-a")
	if _, err := p.store.ConfirmStudioEmailChange(credgen.Unchecked(context.Background()), "mail-b", "hash-a", "revert-x", p.now); !errors.Is(err, storage.ErrStudioEmailChangeInvalid) {
		t.Fatalf("another account confirmed: %v", err)
	}
	if p.email("mail-a") != "mail-a@example.test" || p.email("mail-b") != "mail-b@example.test" {
		t.Fatal("an address moved")
	}
	if found, err := p.store.FindUserByEmail(credgen.Unchecked(context.Background()), "victim@example.test"); err != nil || found != nil {
		t.Fatalf("the asked-for address is held by %+v (%v)", found, err)
	}
	changed, err := p.store.ConfirmStudioEmailChange(credgen.Unchecked(context.Background()), "mail-a", "hash-a", "revert-a", p.now)
	if err != nil || changed.NewEmail != "victim@example.test" || changed.OldEmail != "mail-a@example.test" {
		t.Fatalf("own confirm = %+v %v", changed, err)
	}
}

func TestStudioEmailChange_ConfirmMovesTheAddressOnceAndKillsOldLinks(t *testing.T) {
	p := newEmailChangeProbe(t)
	_, err := p.store.db.ExecContext(credgen.Unchecked(context.Background()), `INSERT INTO password_resets (user_id, token_hash, expires_at) VALUES ($1, $2, $3)`, "mail-a", "reset-a", p.now.Add(time.Hour))
	p.must(err)
	p.must(p.store.CreateEmailVerification(credgen.Unchecked(context.Background()), "mail-a", "mail-a@example.test", "verify-a", p.now.Add(time.Hour)))
	p.ask("mail-a", "New@Example.test", "hash-a")

	changed, err := p.store.ConfirmStudioEmailChange(credgen.Unchecked(context.Background()), "mail-a", "hash-a", "revert-a", p.now)
	p.must(err)
	if p.email("mail-a") != "New@Example.test" || changed.RevertExpiresAt == nil || !changed.RevertExpiresAt.Equal(p.now.Add(domain.StudioEmailRevertTTL)) {
		t.Fatalf("after confirm: %s %+v", p.email("mail-a"), changed)
	}
	user, _ := p.store.FindUserByID(credgen.Unchecked(context.Background()), "mail-a")
	if user.EmailVerifiedAt == nil {
		t.Fatal("the confirmed address is not marked verified")
	}
	if _, err := p.store.ConfirmStudioEmailChange(credgen.Unchecked(context.Background()), "mail-a", "hash-a", "revert-z", p.now); !errors.Is(err, storage.ErrStudioEmailChangeInvalid) {
		t.Fatalf("a spent link worked again: %v", err)
	}
	var openResets int
	p.must(p.store.db.QueryRowContext(credgen.Unchecked(context.Background()), `SELECT count(*) FROM password_resets WHERE user_id = 'mail-a' AND consumed_at IS NULL`).Scan(&openResets))
	if openResets != 0 {
		t.Fatal("a reset link mailed to the old address still works")
	}
	if _, err := p.store.ConsumeEmailVerification(credgen.Unchecked(context.Background()), "verify-a", p.now); !errors.Is(err, storage.ErrEmailVerificationInvalid) {
		t.Fatalf("a verification link for the old address still works: %v", err)
	}
}

func TestStudioEmailChange_ConfirmRefusesExpiredAndTakenAddresses(t *testing.T) {
	p := newEmailChangeProbe(t)
	p.ask("mail-a", "late@example.test", "hash-late")
	if _, err := p.store.ConfirmStudioEmailChange(credgen.Unchecked(context.Background()), "mail-a", "hash-late", "revert-late", p.now.Add(2*time.Hour)); !errors.Is(err, storage.ErrStudioEmailChangeInvalid) {
		t.Fatalf("an expired link worked: %v", err)
	}
	p.ask("mail-a", "MAIL-B@example.test", "hash-taken")
	if _, err := p.store.ConfirmStudioEmailChange(credgen.Unchecked(context.Background()), "mail-a", "hash-taken", "revert-taken", p.now); !errors.Is(err, storage.ErrStudioEmailTaken) {
		t.Fatalf("a taken address: %v", err)
	}
	if p.email("mail-a") != "mail-a@example.test" {
		t.Fatal("the account moved onto a taken address")
	}
}

func TestStudioEmailChange_RevertMovesBackOnceWithinTheWindow(t *testing.T) {
	p := newEmailChangeProbe(t)
	p.ask("mail-a", "moved@example.test", "hash-a")
	_, err := p.store.ConfirmStudioEmailChange(credgen.Unchecked(context.Background()), "mail-a", "hash-a", "revert-a", p.now)
	p.must(err)
	_, err = p.store.db.ExecContext(credgen.Unchecked(context.Background()), `INSERT INTO password_resets (user_id, token_hash, expires_at) VALUES ($1, $2, $3)`, "mail-a", "reset-new", p.now.Add(time.Hour))
	p.must(err)

	if _, err := p.store.RevertStudioEmailChange(credgen.Unchecked(context.Background()), "revert-a", "unusable", p.now.Add(domain.StudioEmailRevertTTL+time.Minute)); !errors.Is(err, storage.ErrStudioEmailChangeInvalid) {
		t.Fatalf("an undo after 72 h worked: %v", err)
	}
	reverted, err := p.store.RevertStudioEmailChange(credgen.Unchecked(context.Background()), "revert-a", "unusable", p.now.Add(time.Hour))
	p.must(err)
	user, _ := p.store.FindUserByID(credgen.Unchecked(context.Background()), "mail-a")
	if reverted.Change.UserID != "mail-a" || user.Email != "mail-a@example.test" || user.PasswordHash != "unusable" {
		t.Fatalf("after undo: %+v %+v", reverted, user)
	}
	if _, err := p.store.RevertStudioEmailChange(credgen.Unchecked(context.Background()), "revert-a", "unusable-2", p.now.Add(time.Hour)); !errors.Is(err, storage.ErrStudioEmailChangeInvalid) {
		t.Fatalf("an undo link worked twice: %v", err)
	}
	var openResets int
	p.must(p.store.db.QueryRowContext(credgen.Unchecked(context.Background()), `SELECT count(*) FROM password_resets WHERE user_id = 'mail-a' AND consumed_at IS NULL`).Scan(&openResets))
	if openResets != 0 {
		t.Fatal("a reset link mailed to the new address survives the undo")
	}
}

// While the old address can still undo a change, no further change is taken:
// a second move would leave that undo link pointing at an address the account
// no longer holds, and the old mailbox could not take the account back.
func TestStudioEmailChange_NoNewChangeWhileAnUndoIsOpen(t *testing.T) {
	p := newEmailChangeProbe(t)
	p.ask("mail-a", "second@example.test", "hash-1")
	_, err := p.store.ConfirmStudioEmailChange(credgen.Unchecked(context.Background()), "mail-a", "hash-1", "revert-1", p.now)
	p.must(err)
	again := func(at time.Time, hash string) error {
		return p.store.CreateStudioEmailChange(credgen.Unchecked(context.Background()), &domain.StudioEmailChange{UserID: "mail-a", OldEmail: "second@example.test", NewEmail: "third@example.test",
			RequestedAt: at, ExpiresAt: at.Add(time.Hour)}, hash)
	}
	if err := again(p.now.Add(time.Hour), "hash-2"); !errors.Is(err, storage.ErrStudioEmailChangeTooSoon) {
		t.Fatalf("a second change inside the undo window: %v", err)
	}
	if pending, err := p.store.PendingStudioEmailChange(credgen.Unchecked(context.Background()), "mail-a", p.now.Add(time.Hour)); err != nil || pending != nil {
		t.Fatalf("the refused change is pending: %+v %v", pending, err)
	}
	// A change filed in a race with the confirm still cannot be confirmed inside the window.
	_, err = p.store.db.ExecContext(credgen.Unchecked(context.Background()), `INSERT INTO studio_email_changes (user_id, old_email, new_email, token_hash, expires_at) VALUES ($1, $2, $3, $4, $5)`,
		"mail-a", "second@example.test", "raced@example.test", "hash-race", p.now.Add(2*time.Hour))
	p.must(err)
	if _, err := p.store.ConfirmStudioEmailChange(credgen.Unchecked(context.Background()), "mail-a", "hash-race", "revert-race", p.now.Add(time.Hour)); !errors.Is(err, storage.ErrStudioEmailChangeInvalid) {
		t.Fatalf("a raced change confirmed inside the undo window: %v", err)
	}
	later := p.now.Add(domain.StudioEmailRevertTTL + time.Minute)
	p.must(again(later, "hash-3"))
	_, err = p.store.ConfirmStudioEmailChange(credgen.Unchecked(context.Background()), "mail-a", "hash-3", "revert-3", later)
	p.must(err)
	if p.email("mail-a") != "third@example.test" {
		t.Fatalf("address = %s", p.email("mail-a"))
	}
}

// An undone change opens no window: the account may change again at once.
func TestStudioEmailChange_AnUndoneChangeDoesNotBlockTheNext(t *testing.T) {
	p := newEmailChangeProbe(t)
	p.ask("mail-a", "moved@example.test", "hash-1")
	_, err := p.store.ConfirmStudioEmailChange(credgen.Unchecked(context.Background()), "mail-a", "hash-1", "revert-1", p.now)
	p.must(err)
	_, err = p.store.RevertStudioEmailChange(credgen.Unchecked(context.Background()), "revert-1", "unusable", p.now)
	p.must(err)
	p.ask("mail-a", "again@example.test", "hash-2")
}

func TestStudioEmailChange_RevertRefusesAnOldAddressSomeoneElseTook(t *testing.T) {
	p := newEmailChangeProbe(t)
	p.ask("mail-a", "moved@example.test", "hash-a")
	_, err := p.store.ConfirmStudioEmailChange(credgen.Unchecked(context.Background()), "mail-a", "hash-a", "revert-a", p.now)
	p.must(err)
	p.must(p.store.CreateUser(credgen.Unchecked(context.Background()), &domain.User{ID: "mail-c", Username: "mail-c", Email: "mail-a@example.test", PasswordHash: "x", Role: "user", Active: true}))
	if _, err := p.store.RevertStudioEmailChange(credgen.Unchecked(context.Background()), "revert-a", "unusable", p.now); !errors.Is(err, storage.ErrStudioEmailTaken) {
		t.Fatalf("undo onto a taken address: %v", err)
	}
	if p.email("mail-a") != "moved@example.test" {
		t.Fatal("the account moved")
	}
}

// An attacker asks to move their own account to the victim's address. The link
// lands in the victim's mailbox and fails for the victim, so a later sign-in
// with Google by that address never reaches the attacker's account.
func TestStudioEmailChange_OAuthByAddressNeverReachesTheAsker(t *testing.T) {
	p := newEmailChangeProbe(t)
	p.ask("mail-a", "mail-b@example.test", "hash-attack")
	if _, err := p.store.ConfirmStudioEmailChange(credgen.Unchecked(context.Background()), "mail-b", "hash-attack", "revert-attack", p.now); !errors.Is(err, storage.ErrStudioEmailChangeInvalid) {
		t.Fatalf("the victim's click confirmed the attacker's change: %v", err)
	}
	found, err := p.store.FindUserByEmail(credgen.Unchecked(context.Background()), "mail-b@example.test")
	if err != nil || found == nil || found.ID != "mail-b" {
		t.Fatalf("a sign-in by the victim's address reaches %+v (%v)", found, err)
	}
}

// After a change, the identity linked by subject still reaches the account; a
// new provider account on the old address does not, it is a stranger.
func TestStudioEmailChange_OldIdentityKeepsItsSubjectLinkOnly(t *testing.T) {
	p := newEmailChangeProbe(t)
	p.must(p.store.LinkStudioIdentity(credgen.Unchecked(context.Background()), "google", "sub-a", "mail-a", "mail-a@example.test"))
	p.ask("mail-a", "moved@example.test", "hash-a")
	_, err := p.store.ConfirmStudioEmailChange(credgen.Unchecked(context.Background()), "mail-a", "hash-a", "revert-a", p.now)
	p.must(err)
	if byLink, err := p.store.FindUserByIdentity(credgen.Unchecked(context.Background()), "google", "sub-a"); err != nil || byLink == nil || byLink.ID != "mail-a" {
		t.Fatalf("the linked identity reaches %+v (%v)", byLink, err)
	}
	if byOldAddress, err := p.store.FindUserByEmail(credgen.Unchecked(context.Background()), "mail-a@example.test"); err != nil || byOldAddress != nil {
		t.Fatalf("the old address still finds %+v (%v)", byOldAddress, err)
	}
}

// Whoever moved the account may have linked their own provider account to the
// new address; the undo removes every link made since the change.
func TestStudioEmailChange_RevertUnlinksIdentitiesAddedSinceTheChange(t *testing.T) {
	p := newEmailChangeProbe(t)
	p.must(p.store.LinkStudioIdentity(credgen.Unchecked(context.Background()), "google", "sub-owner", "mail-a", "mail-a@example.test"))
	p.ask("mail-a", "thief@example.test", "hash-a")
	_, err := p.store.ConfirmStudioEmailChange(credgen.Unchecked(context.Background()), "mail-a", "hash-a", "revert-a", p.now)
	p.must(err)
	p.must(p.store.LinkStudioIdentity(credgen.Unchecked(context.Background()), "github", "sub-thief", "mail-a", "thief@example.test"))
	p.must(p.store.LinkStudioIdentity(credgen.Unchecked(context.Background()), "google", "sub-thief", "mail-a", "Thief@Example.test"))

	_, err = p.store.RevertStudioEmailChange(credgen.Unchecked(context.Background()), "revert-a", "unusable", p.now)
	p.must(err)
	for _, subject := range []struct{ provider, subject string }{{"github", "sub-thief"}, {"google", "sub-thief"}} {
		if user, err := p.store.FindUserByIdentity(credgen.Unchecked(context.Background()), subject.provider, subject.subject); err != nil || user != nil {
			t.Fatalf("%s/%s still reaches %+v (%v)", subject.provider, subject.subject, user, err)
		}
	}
	if owner, err := p.store.FindUserByIdentity(credgen.Unchecked(context.Background()), "google", "sub-owner"); err != nil || owner == nil || owner.ID != "mail-a" {
		t.Fatalf("the owner's own link was removed: %+v (%v)", owner, err)
	}
}

// sshKey files an active SSH key for userID, made at.
func (p emailChangeProbe) sshKey(id, userID string, at time.Time) {
	p.t.Helper()
	_, err := p.store.db.ExecContext(credgen.Unchecked(context.Background()), `INSERT INTO ssh_keys (id, user_id, name, algorithm, public_key, fingerprint_sha256, created_at)
		VALUES ($1, $2, 'k', 'ssh-ed25519', 'AAAA', $1, $3)`, id, userID, at)
	p.must(err)
}

func (p emailChangeProbe) sshKeyRevoked(id string) bool {
	p.t.Helper()
	var revoked bool
	p.must(p.store.db.QueryRowContext(credgen.Unchecked(context.Background()), `SELECT revoked_at IS NOT NULL FROM ssh_keys WHERE id = $1`, id).Scan(&revoked))
	return revoked
}

// The undo revokes every SSH key of the account: one added by whoever moved
// it opens database tunnels without a session, and keys made before the
// request may be theirs too.
func TestStudioEmailChange_RevertRevokesEverySSHKey(t *testing.T) {
	p := newEmailChangeProbe(t)
	p.sshKey("key-before", "mail-a", p.now.Add(-time.Hour))
	p.ask("mail-a", "thief@example.test", "hash-a")
	_, err := p.store.ConfirmStudioEmailChange(credgen.Unchecked(context.Background()), "mail-a", "hash-a", "revert-a", p.now)
	p.must(err)
	p.sshKey("key-after", "mail-a", p.now.Add(time.Minute))
	p.sshKey("key-stranger", "mail-b", p.now.Add(time.Minute))

	undone, err := p.store.RevertStudioEmailChange(credgen.Unchecked(context.Background()), "revert-a", "unusable", p.now.Add(time.Hour))
	p.must(err)
	if !p.sshKeyRevoked("key-before") || !p.sshKeyRevoked("key-after") || undone.SSHKeysRevoked != 2 {
		t.Fatalf("keys left working after the undo: %+v", undone)
	}
	if p.sshKeyRevoked("key-stranger") {
		t.Fatal("another account's key was revoked")
	}
}

// enrol turns on two-step sign-in for userID as if it had been set up at.
func (p emailChangeProbe) enrol(userID string, at time.Time) {
	p.t.Helper()
	ctx := credgen.Unchecked(context.Background())
	p.must(p.store.BeginStudioMFA(ctx, userID))
	p.must(p.store.ConfirmStudioMFA(ctx, userID, 1, []string{"code-" + userID}, at))
	_, err := p.store.db.ExecContext(ctx, `UPDATE studio_mfa SET created_at = $2, enrolled_at = $2 WHERE user_id = $1`, userID, at)
	p.must(err)
}

func (p emailChangeProbe) secondStepRows(userID string) int {
	p.t.Helper()
	var rows int
	p.must(p.store.db.QueryRowContext(credgen.Unchecked(context.Background()), `SELECT (SELECT count(*) FROM studio_mfa WHERE user_id = $1) + (SELECT count(*) FROM studio_mfa_recovery_codes WHERE user_id = $1)`, userID).Scan(&rows))
	return rows
}

func (p emailChangeProbe) confirmAndUndo(userID string) *domain.StudioEmailRevert {
	p.t.Helper()
	p.ask(userID, userID+"-moved@example.test", "hash-"+userID)
	_, err := p.store.ConfirmStudioEmailChange(credgen.Unchecked(context.Background()), userID, "hash-"+userID, "revert-"+userID, p.now)
	p.must(err)
	undone, err := p.store.RevertStudioEmailChange(credgen.Unchecked(context.Background()), "revert-"+userID, "unusable", p.now.Add(time.Hour))
	p.must(err)
	return undone
}

// A second step set up since the cut-off may be the mover's, and would lock the
// owner out after "Forgot password"; one from before stays.
func TestStudioEmailChange_RevertDropsASecondStepSetUpSinceTheRequest(t *testing.T) {
	p := newEmailChangeProbe(t)
	p.enrol("mail-a", p.now.Add(30*time.Second))
	p.enrol("mail-b", p.now.Add(-domain.StudioSessionTTL-time.Hour))

	if undone := p.confirmAndUndo("mail-a"); !undone.SecondStepRemoved || p.secondStepRows("mail-a") != 0 {
		t.Fatalf("the mover's second step survived the undo: %+v, %d rows", undone, p.secondStepRows("mail-a"))
	}
	if undone := p.confirmAndUndo("mail-b"); undone.SecondStepRemoved || p.secondStepRows("mail-b") != 2 {
		t.Fatalf("the owner's own second step was removed: %+v, %d rows", undone, p.secondStepRows("mail-b"))
	}
}

// file inserts a row as is, foreign keys unchecked: these tests are about
// which rows the undo takes, not about the parents those rows hang from.
func (p emailChangeProbe) file(query string, args ...any) {
	p.t.Helper()
	ctx := credgen.Unchecked(context.Background())
	tx, err := p.store.db.BeginTx(ctx, nil)
	p.must(err)
	defer func() { _ = tx.Rollback() }()
	_, err = tx.ExecContext(ctx, `SET LOCAL session_replication_role = replica`)
	p.must(err)
	_, err = tx.ExecContext(ctx, query, args...)
	p.must(err)
	p.must(tx.Commit())
}

func (p emailChangeProbe) count(query string, args ...any) int {
	p.t.Helper()
	var n int
	p.must(p.store.db.QueryRowContext(credgen.Unchecked(context.Background()), query, args...).Scan(&n))
	return n
}

// keysMadeBy files one of each key and token userID can make for others to use.
func (p emailChangeProbe) keysMadeBy(userID string, at time.Time) {
	p.t.Helper()
	p.file(`INSERT INTO service_account_keys (key_id, service_account_id, secret_hash, hash_alg, expires_at, created_by, created_at)
		VALUES ($1, 'sa-x', 'h', 'argon2id', $3, $2, $4)`, "EXSK-"+userID, userID, at.Add(24*time.Hour), at)
	p.file(`INSERT INTO storage_s3_keys (id, project_id, name, access_key_id, can_read, can_write, can_delete, created_by, created_at)
		VALUES ($1, 'proj-x', 'k', $1, true, true, true, $2, $3)`, "s3-"+userID, userID, at)
	p.file(`INSERT INTO site_deploy_tokens (id, site_id, project_id, name, token_hash, token_prefix, created_by, created_at, expires_at, container_id)
		VALUES ($1, 'site-x', 'proj-x', 't', $1, 'p', $2, $3, $4, 'proj-x')`, "deploy-"+userID, userID, at, at.Add(24*time.Hour))
}

func (p emailChangeProbe) liveKeysMadeBy(userID string) int {
	return p.count(`SELECT (SELECT count(*) FROM service_account_keys WHERE created_by = $1 AND status = 'active')
		+ (SELECT count(*) FROM storage_s3_keys WHERE created_by = $1)
		+ (SELECT count(*) FROM site_deploy_tokens WHERE created_by = $1)`, userID)
}

// Keys and tokens the account made act without a session, so the undo takes
// every one of them, older ones included: the mover may have made them before
// asking for the change.
func TestStudioEmailChange_RevertRevokesEveryKeyTheAccountMade(t *testing.T) {
	p := newEmailChangeProbe(t)
	p.keysMadeBy("mail-a", p.now.Add(-time.Hour))
	p.keysMadeBy("mail-b", p.now.Add(-time.Hour))
	undone := p.confirmAndUndo("mail-a")
	if p.liveKeysMadeBy("mail-a") != 0 || undone.ServiceAccountKeysRevoked != 1 || undone.StorageKeysRevoked != 1 || undone.DeployTokensRevoked != 1 {
		t.Fatalf("keys left working after the undo: %d live, %+v", p.liveKeysMadeBy("mail-a"), undone)
	}
	if p.liveKeysMadeBy("mail-b") != 3 {
		t.Fatal("another account's keys were taken")
	}
}

func (p emailChangeProbe) invite(userID, invitee string, at time.Time) {
	p.t.Helper()
	p.file(`INSERT INTO pending_invites (org_id, email, role, invited_by, token_hash, expires_at, created_at) VALUES ('org-x', $2, 'admin', $1, $2, $3, $4)`,
		userID, invitee, at.Add(24*time.Hour), at)
	p.file(`INSERT INTO email_invites (org_id, inviter_user_id, invitee_email, role, token_hash, expires_at, created_at) VALUES ('org-x', $1, $2, 'admin', $2, $3, $4)`,
		userID, invitee, at.Add(24*time.Hour), at)
}

func (p emailChangeProbe) openInvites(invitee string) int {
	return p.count(`SELECT (SELECT count(*) FROM pending_invites WHERE email = $1) + (SELECT count(*) FROM email_invites WHERE invitee_email = $1 AND consumed_at IS NULL)`, invitee)
}

// An invite sent since the cut-off may bring the mover back as a member of its
// own; the owner's earlier invites stay.
func TestStudioEmailChange_RevertDropsInvitesSentSinceTheRequest(t *testing.T) {
	p := newEmailChangeProbe(t)
	p.invite("mail-a", "colleague@example.test", p.now.Add(-domain.StudioSessionTTL-time.Hour))
	p.invite("mail-a", "thief-again@example.test", p.now.Add(time.Minute))
	p.invite("mail-b", "friend@example.test", p.now.Add(time.Minute))
	undone := p.confirmAndUndo("mail-a")
	if p.openInvites("thief-again@example.test") != 0 || undone.InvitesDropped != 2 {
		t.Fatalf("the mover's invite survived the undo: %d open, %+v", p.openInvites("thief-again@example.test"), undone)
	}
	if p.openInvites("colleague@example.test") != 2 || p.openInvites("friend@example.test") != 2 {
		t.Fatal("an older or another account's invite was dropped")
	}
}

// Every session and access token goes in the same transaction that moves the
// address back, so no request authenticates with one once the undo is committed.
func TestStudioEmailChange_RevertEndsEveryTokenInTheSameCommit(t *testing.T) {
	p := newEmailChangeProbe(t)
	ctx := credgen.Unchecked(context.Background())
	p.ask("mail-a", "mail-a-moved@example.test", "hash-a")
	_, err := p.store.ConfirmStudioEmailChange(ctx, "mail-a", "hash-a", "revert-a", p.now)
	p.must(err)
	// What the mover signs in with and mints once the address is theirs.
	for _, token := range []struct{ hash, user, scopes string }{{"sess-a", "mail-a", "session"}, {"pat-a", "mail-a", "read,write"}, {"sess-b", "mail-b", "session"}} {
		p.must(p.store.CreateToken(ctx, &domain.AccessToken{TokenHash: token.hash, TokenPrefix: "x", UserID: token.user, Name: "t", Scopes: token.scopes}))
	}
	undone, err := p.store.RevertStudioEmailChange(ctx, "revert-a", "unusable", p.now.Add(time.Hour))
	p.must(err)
	left := p.count(`SELECT count(*) FROM access_tokens WHERE user_id = 'mail-a'`)
	if left != 0 || undone.TokensEnded != 2 {
		t.Fatalf("%d tokens left after the undo committed, %+v", left, undone)
	}
	if p.count(`SELECT count(*) FROM access_tokens WHERE user_id = 'mail-b'`) != 1 {
		t.Fatal("another account's session ended")
	}
}

// Confirming ends every session of the account in the commit that moves the
// address; access tokens stay, as they did not sign in with the address.
func TestStudioEmailChange_ConfirmEndsEverySessionInTheSameCommit(t *testing.T) {
	p := newEmailChangeProbe(t)
	ctx := credgen.Unchecked(context.Background())
	for _, token := range []struct{ hash, user, scopes string }{{"sess-a", "mail-a", "session"}, {"sess-a2", "mail-a", "read, session"}, {"pat-a", "mail-a", "read,write"}, {"sess-b", "mail-b", "session"}} {
		p.must(p.store.CreateToken(ctx, &domain.AccessToken{TokenHash: token.hash, TokenPrefix: "x", UserID: token.user, Name: "t", Scopes: token.scopes}))
	}
	p.ask("mail-a", "mail-a-moved@example.test", "hash-a")
	_, err := p.store.ConfirmStudioEmailChange(ctx, "mail-a", "hash-a", "revert-a", p.now)
	p.must(err)
	left := p.count(`SELECT count(*) FROM access_tokens WHERE user_id = 'mail-a'`)
	if left != 1 {
		t.Fatalf("want only the access token left after the confirm committed, have %d tokens", left)
	}
	if p.count(`SELECT count(*) FROM access_tokens WHERE token_hash = 'pat-a'`) != 1 || p.count(`SELECT count(*) FROM access_tokens WHERE user_id = 'mail-b'`) != 1 {
		t.Fatal("the confirm ended an access token or another account's session")
	}
}
