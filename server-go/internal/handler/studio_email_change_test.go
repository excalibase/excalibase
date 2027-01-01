package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/abuse"
	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	accountEmailChangePath = "/api/auth/email-change"
	accountConfirmPath     = "/api/auth/email-change/confirm"
	accountRevertPath      = "/api/auth/email-change/revert"
	accountMovedTo         = "moved@example.test"
	accountOldAddress      = "mfa@example.test"
)

// memEmailChanges keeps changes of address the way the Postgres store does,
// moving the address on the users of the shared mock user store.
type memEmailChanges struct {
	mu      sync.Mutex
	users   *mockUserStore
	changes []*memEmailChange
	// What the store reports an undo took besides the change itself.
	took domain.StudioEmailRevert
	// tokens is where the store ends sessions and access tokens in its commit.
	tokens auth.CredentialTokens
	// reviews are the undo reviews the store holds, by account.
	reviews map[string]*domain.StudioEmailUndoReview
	// pages are the review pages asked for, in order.
	pages []domain.UndoReviewPage
}

type memEmailChange struct {
	change     domain.StudioEmailChange
	tokenHash  string
	revertHash string
	reverted   bool
}

func newMemEmailChanges(users *mockUserStore, tokens auth.CredentialTokens) *memEmailChanges {
	return &memEmailChanges{users: users, tokens: tokens}
}

func (m *memEmailChanges) undoOpen(userID string, now time.Time) bool {
	for _, c := range m.changes {
		if c.change.UserID == userID && c.change.ConfirmedAt != nil && !c.reverted && c.change.RevertExpiresAt.After(now) {
			return true
		}
	}
	return false
}

func (m *memEmailChanges) dropOpen(userID string) bool {
	kept, dropped := m.changes[:0:0], false
	for _, c := range m.changes {
		if c.change.UserID == userID && c.change.ConfirmedAt == nil {
			dropped = true
			continue
		}
		kept = append(kept, c)
	}
	m.changes = kept
	return dropped
}

func (m *memEmailChanges) CreateStudioEmailChange(_ context.Context, change *domain.StudioEmailChange, tokenHash string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.undoOpen(change.UserID, change.RequestedAt) {
		return storage.ErrStudioEmailChangeTooSoon
	}
	m.dropOpen(change.UserID)
	m.changes = append(m.changes, &memEmailChange{change: *change, tokenHash: tokenHash})
	return nil
}

func (m *memEmailChanges) PendingStudioEmailChange(_ context.Context, userID string, now time.Time) (*domain.StudioEmailChange, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, c := range m.changes {
		if c.change.UserID == userID && c.change.ConfirmedAt == nil && c.change.ExpiresAt.After(now) {
			found := c.change
			return &found, nil
		}
	}
	return nil, nil
}

func (m *memEmailChanges) CancelStudioEmailChange(_ context.Context, userID string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.dropOpen(userID), nil
}

// move puts the account on to, while it still holds from and nobody else holds to.
func (m *memEmailChanges) move(userID, from, to string, now time.Time) (*domain.User, error) {
	m.users.mu.Lock()
	defer m.users.mu.Unlock()
	user := m.users.users[userID]
	if user == nil || !strings.EqualFold(user.Email, from) {
		return nil, storage.ErrStudioEmailChangeInvalid
	}
	for _, other := range m.users.users {
		if other.ID != userID && strings.EqualFold(other.Email, to) {
			return nil, storage.ErrStudioEmailTaken
		}
	}
	user.Email, user.EmailVerifiedAt = to, &now
	return user, nil
}

func (m *memEmailChanges) ConfirmStudioEmailChange(_ context.Context, userID, tokenHash, revertHash string, now time.Time) (*domain.StudioEmailChange, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.undoOpen(userID, now) {
		return nil, storage.ErrStudioEmailChangeInvalid
	}
	for _, c := range m.changes {
		if c.tokenHash != tokenHash || c.change.UserID != userID || c.change.ConfirmedAt != nil || !c.change.ExpiresAt.After(now) {
			continue
		}
		if _, err := m.move(userID, c.change.OldEmail, c.change.NewEmail, now); err != nil {
			return nil, err
		}
		until := now.Add(domain.StudioEmailRevertTTL)
		c.change.ConfirmedAt, c.change.RevertExpiresAt, c.revertHash = &now, &until, revertHash
		if _, err := auth.EndCredentials(context.Background(), m.tokens, userID, auth.CredentialSweep{}); err != nil {
			return nil, err
		}
		found := c.change
		return &found, nil
	}
	return nil, storage.ErrStudioEmailChangeInvalid
}

func (m *memEmailChanges) RevertStudioEmailChange(_ context.Context, revertHash, passwordHash string, now time.Time) (*domain.StudioEmailRevert, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, c := range m.changes {
		if c.revertHash == "" || c.revertHash != revertHash || c.reverted || !c.change.RevertExpiresAt.After(now) {
			continue
		}
		user, err := m.move(c.change.UserID, c.change.NewEmail, c.change.OldEmail, now)
		if err != nil {
			return nil, err
		}
		user.PasswordHash, c.reverted = passwordHash, true
		if _, err := auth.EndCredentials(context.Background(), m.tokens, c.change.UserID, auth.CredentialSweep{AccessKeys: true}); err != nil {
			return nil, err
		}
		undone := m.took
		undone.Change = c.change
		return &undone, nil
	}
	return nil, storage.ErrStudioEmailChangeInvalid
}

func (m *memEmailChanges) UndoneStudioEmailChange(_ context.Context, userID string, _ time.Time, page domain.UndoReviewPage) (*domain.StudioEmailUndoReview, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pages = append(m.pages, page)
	return m.reviews[userID], nil
}

func (f *accountFixture) emailChangeBody(newEmail, code string) string {
	body := `{"newEmail":"` + newEmail + `","password":"` + f.password + `"`
	if code != "" {
		body += `,"code":"` + code + `"`
	}
	return body + "}"
}

func (f *accountFixture) address(userID string) string {
	user, _ := f.us.FindUserByID(context.Background(), userID)
	return user.Email
}

// linkToken reads the token from the fragment of the link in the last mail to address.
func (f *accountFixture) linkToken(t *testing.T, address, path string) string {
	t.Helper()
	f.mail.mu.Lock()
	defer f.mail.mu.Unlock()
	for i := len(f.mail.sent) - 1; i >= 0; i-- {
		msg := f.mail.sent[i]
		if msg.To[0] != address {
			continue
		}
		prefix := accountStudioURL + path + "#"
		at := strings.Index(msg.TextBody, prefix)
		if at < 0 {
			t.Fatalf("the mail to %s has no %s link:\n%s", address, path, msg.TextBody)
		}
		fragment := strings.Fields(msg.TextBody[at+len(prefix):])[0]
		values, err := url.ParseQuery(fragment)
		if err != nil || values.Get("token") == "" {
			t.Fatalf("link fragment %q: %v", fragment, err)
		}
		return values.Get("token")
	}
	t.Fatalf("no mail to %s", address)
	return ""
}

func (f *accountFixture) requestChange(t *testing.T, newEmail string) string {
	t.Helper()
	w := f.call(http.MethodPost, accountEmailChangePath, f.session, f.emailChangeBody(newEmail, ""))
	if w.Code != http.StatusAccepted {
		t.Fatalf("request: %d %s", w.Code, w.Body.String())
	}
	return f.linkToken(t, newEmail, "/account/email-change/confirm")
}

func (f *accountFixture) confirm(token, session string) *httptest.ResponseRecorder {
	return f.call(http.MethodPost, accountConfirmPath, session, `{"token":"`+token+`"}`)
}

func (f *accountFixture) confirmed(t *testing.T) (session, revertToken string) {
	t.Helper()
	w := f.confirm(f.requestChange(t, accountMovedTo), f.session)
	if w.Code != http.StatusOK {
		t.Fatalf("confirm: %d %s", w.Code, w.Body.String())
	}
	session, _ = decodeMFABody(t, w)["token"].(string)
	return session, f.linkToken(t, accountOldAddress, "/email-change/revert")
}

func TestEmailChange_NeedsThePasswordAndTheCode(t *testing.T) {
	cheapPasswords(t)
	f := newAccountFixture(t)
	if w := f.call(http.MethodPost, accountEmailChangePath, f.session, `{"newEmail":"`+accountMovedTo+`","password":"wrong-password"}`); w.Code != http.StatusForbidden {
		t.Fatalf("wrong password: %d %s", w.Code, w.Body.String())
	}
	secret, _ := f.enrol(t)
	for name, code := range map[string]string{"missing": "", "wrong": "000000"} {
		if w := f.call(http.MethodPost, accountEmailChangePath, f.session, f.emailChangeBody(accountMovedTo, code)); w.Code != http.StatusBadRequest {
			t.Fatalf("%s code: %d %s", name, w.Code, w.Body.String())
		}
	}
	if len(f.mail.sent) != 0 || len(f.changes.changes) != 0 {
		t.Fatal("a refused request filed or mailed something")
	}
	if w := f.call(http.MethodPost, accountEmailChangePath, f.session, f.emailChangeBody(accountMovedTo, f.code(t, secret))); w.Code != http.StatusAccepted {
		t.Fatalf("right code: %d %s", w.Code, w.Body.String())
	}
}

// A free address and one another account holds get the same answer and the
// same pending state; only the mailbox of the taken one learns why nothing came.
func TestEmailChange_ATakenAddressLooksTheSame(t *testing.T) {
	cheapPasswords(t)
	free, taken := newAccountFixture(t), newAccountFixture(t)
	freeAnswer := free.call(http.MethodPost, accountEmailChangePath, free.session, free.emailChangeBody(accountMovedTo, ""))
	takenAnswer := taken.call(http.MethodPost, accountEmailChangePath, taken.session, taken.emailChangeBody("BOSS@example.test", ""))
	if freeAnswer.Code != http.StatusAccepted || takenAnswer.Code != freeAnswer.Code {
		t.Fatalf("answers %d / %d", freeAnswer.Code, takenAnswer.Code)
	}
	freeBody, takenBody := decodeMFABody(t, freeAnswer), decodeMFABody(t, takenAnswer)
	if len(freeBody) != len(takenBody) || freeBody["status"] != takenBody["status"] || freeBody["expiresAt"] != takenBody["expiresAt"] {
		t.Fatalf("bodies differ: %v / %v", freeBody, takenBody)
	}
	freePending := decodeMFABody(t, free.call(http.MethodGet, accountEmailChangePath, free.session, ""))
	takenPending := decodeMFABody(t, taken.call(http.MethodGet, accountEmailChangePath, taken.session, ""))
	if freePending["pending"] == nil || takenPending["pending"] == nil {
		t.Fatalf("pending: %v / %v", freePending, takenPending)
	}
	msg := taken.mail.sent[0]
	if len(taken.mail.sent) != 1 || msg.To[0] != "BOSS@example.test" || strings.Contains(msg.TextBody, "#token=") || !strings.Contains(msg.TextBody, "already has an account") {
		t.Fatalf("taken mail %+v", taken.mail.sent)
	}
	if taken.address(mfaUserID) != accountOldAddress || taken.address(mfaAdminID) != "boss@example.test" {
		t.Fatal("an address moved")
	}
}

func TestEmailChange_RefusesBadAddresses(t *testing.T) {
	f := newAccountFixture(t)
	f.policy.refuse["temp@disposable.test"] = &abuse.EmailRefusal{Kind: abuse.KindDisposable}
	for name, address := range map[string]string{"not an address": "nope", "the current one": "MFA@example.test", "a blocked one": "temp@disposable.test"} {
		if w := f.call(http.MethodPost, accountEmailChangePath, f.session, f.emailChangeBody(address, "")); w.Code < 400 || w.Code >= 500 {
			t.Errorf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}
	if len(f.mail.sent) != 0 {
		t.Fatal("a refused address got mail")
	}
}

func TestEmailChange_AnAccountWithNoPasswordUsesTheResetLinkFirst(t *testing.T) {
	f := newAccountFixture(t)
	f.h.SetPasswordless(&fakePasswordless{marked: map[string]bool{mfaUserID: true}})
	w := f.call(http.MethodPost, accountEmailChangePath, f.session, f.emailChangeBody(accountMovedTo, ""))
	if w.Code != http.StatusConflict || decodeMFABody(t, w)["code"] != "use_reset_link" {
		t.Fatalf("passwordless: %d %s", w.Code, w.Body.String())
	}
}

func TestEmailChange_NeedsOutgoingMail(t *testing.T) {
	f := newAccountFixture(t)
	f.account.mailer = NewStudioAccountMailer(nil, accountStudioURL, "Excalibase")
	if w := f.call(http.MethodPost, accountEmailChangePath, f.session, f.emailChangeBody(accountMovedTo, "")); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("no mail: %d %s", w.Code, w.Body.String())
	}
}

// The link works only for the account that asked: opened by another account
// or signed out, it moves nothing and stays unspent.
func TestEmailChange_ConfirmIsBoundToTheAskingAccount(t *testing.T) {
	cheapPasswords(t)
	f := newAccountFixture(t)
	token := f.requestChange(t, accountMovedTo)
	stranger := f.signIn(t, "boss")
	if w := f.confirm(token, stranger); w.Code != http.StatusBadRequest {
		t.Fatalf("another account: %d %s", w.Code, w.Body.String())
	}
	if w := f.confirm(token, ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("signed out: %d %s", w.Code, w.Body.String())
	}
	if f.address(mfaUserID) != accountOldAddress || f.address(mfaAdminID) != "boss@example.test" {
		t.Fatal("an address moved")
	}
	if w := f.confirm(token, f.session); w.Code != http.StatusOK {
		t.Fatalf("the asking account: %d %s", w.Code, w.Body.String())
	}
}

func TestEmailChange_ConfirmMovesTheAddressAndEndsOtherSessions(t *testing.T) {
	cheapPasswords(t)
	f := newAccountFixture(t)
	logs := recordLogs(t)
	other := f.signIn(t, "mfauser")
	key := f.accessKey(t, mfaUserID)
	token := f.requestChange(t, accountMovedTo)
	w := f.confirm(token, f.session)
	if w.Code != http.StatusOK {
		t.Fatalf("confirm: %d %s", w.Code, w.Body.String())
	}
	fresh, _ := decodeMFABody(t, w)["token"].(string)
	if f.address(mfaUserID) != accountMovedTo || fresh == "" || !f.alive(fresh) {
		t.Fatalf("after confirm: %s %s", f.address(mfaUserID), w.Body.String())
	}
	if f.alive(other) || f.alive(f.session) || !f.alive(key) {
		t.Fatal("sessions survived or an access key went")
	}
	if w := f.confirm(token, fresh); w.Code != http.StatusBadRequest {
		t.Fatalf("a spent link: %d", w.Code)
	}
	revert := f.linkToken(t, accountOldAddress, "/email-change/revert")
	if got := f.auditActions(); got[len(got)-1] != "studio_account.email_change" {
		t.Fatalf("audit %v", got)
	}
	entry := f.audit.entries[len(f.audit.entries)-1]
	if !strings.Contains(entry.Details, accountOldAddress) || !strings.Contains(entry.Details, accountMovedTo) {
		t.Fatalf("audit details %q", entry.Details)
	}
	for _, secret := range []string{token, revert, fresh, f.password} {
		if strings.Contains(logs.String(), secret) {
			t.Fatalf("a secret reached the log: %s", logs.String())
		}
	}
}

func TestEmailChange_ExpiredOrCancelledLinksDoNothing(t *testing.T) {
	cheapPasswords(t)
	f := newAccountFixture(t)
	token := f.requestChange(t, accountMovedTo)
	f.clock = f.clock.Add(domain.StudioEmailChangeTTL + time.Minute)
	if w := f.confirm(token, f.session); w.Code != http.StatusBadRequest {
		t.Fatalf("expired: %d", w.Code)
	}
	token = f.requestChange(t, "second@example.test")
	if w := f.call(http.MethodDelete, accountEmailChangePath, f.session, ""); w.Code != http.StatusOK {
		t.Fatalf("cancel: %d %s", w.Code, w.Body.String())
	}
	if w := f.confirm(token, f.session); w.Code != http.StatusBadRequest {
		t.Fatalf("cancelled: %d", w.Code)
	}
	if f.address(mfaUserID) != accountOldAddress {
		t.Fatal("the address moved")
	}
}

func TestEmailChange_NoSecondChangeWhileTheUndoIsOpen(t *testing.T) {
	f := newAccountFixture(t)
	session, _ := f.confirmed(t)
	f.session = session
	if w := f.call(http.MethodPost, accountEmailChangePath, f.session, f.emailChangeBody("third@example.test", "")); w.Code != http.StatusConflict {
		t.Fatalf("second change: %d %s", w.Code, w.Body.String())
	}
}

func TestEmailChange_RevertTakesTheAccountBackAndEndsEverything(t *testing.T) {
	cheapPasswords(t)
	f := newAccountFixture(t)
	session, revert := f.confirmed(t)
	key := f.accessKey(t, mfaUserID)
	w := f.call(http.MethodPost, accountRevertPath, "", `{"token":"`+revert+`"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("revert: %d %s", w.Code, w.Body.String())
	}
	if f.address(mfaUserID) != accountOldAddress || f.alive(session) || f.alive(key) {
		t.Fatal("the undo left the address or a credential")
	}
	if f.login("mfauser").Code == http.StatusOK {
		t.Fatal("the password still signs in after an undo")
	}
	last := f.mail.sent[len(f.mail.sent)-1]
	if last.To[0] != accountOldAddress || !strings.Contains(last.TextBody, accountStudioURL+"/forgot-password") {
		t.Fatalf("undo notice %+v", last)
	}
	if got := f.auditActions(); got[len(got)-1] != "studio_account.email_revert" {
		t.Fatalf("audit %v", got)
	}
	if w := f.call(http.MethodPost, accountRevertPath, "", `{"token":"`+revert+`"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("an undo link worked twice: %d", w.Code)
	}
}

func TestEmailChange_RevertAfterTheWindowDoesNothing(t *testing.T) {
	cheapPasswords(t)
	f := newAccountFixture(t)
	_, revert := f.confirmed(t)
	f.clock = f.clock.Add(domain.StudioEmailRevertTTL + time.Minute)
	if w := f.call(http.MethodPost, accountRevertPath, "", `{"token":"`+revert+`"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("late undo: %d %s", w.Code, w.Body.String())
	}
	if f.address(mfaUserID) != accountMovedTo {
		t.Fatal("a late undo moved the account")
	}
}

// The undo's mail says what it took, and a second step it removed loses its
// sealed secret too, so the owner enrols afresh after "Forgot password".
func TestEmailChange_RevertForgetsTheMoversSecondStep(t *testing.T) {
	cheapPasswords(t)
	f := newAccountFixture(t)
	_, revert := f.confirmed(t)
	f.changes.took = domain.StudioEmailRevert{SSHKeysRevoked: 1, SecondStepRemoved: true}
	f.vault.data[studioMFAVaultPath(mfaUserID)] = map[string]string{"secret": "the-movers"}
	if w := f.call(http.MethodPost, accountRevertPath, "", `{"token":"`+revert+`"}`); w.Code != http.StatusOK {
		t.Fatalf("revert: %d %s", w.Code, w.Body.String())
	}
	if _, kept := f.vault.data[studioMFAVaultPath(mfaUserID)]; kept {
		t.Fatal("the removed second step's secret is still sealed")
	}
	last := f.mail.sent[len(f.mail.sent)-1]
	if !strings.Contains(last.TextBody, "every SSH key was revoked") || !strings.Contains(last.TextBody, "two-step sign-in set up since the change was removed") {
		t.Fatalf("undo notice:\n%s", last.TextBody)
	}
	entry := f.audit.entries[len(f.audit.entries)-1]
	if !strings.Contains(entry.Details, `"sshKeysRevoked":1`) || !strings.Contains(entry.Details, `"secondStepRemoved":true`) {
		t.Fatalf("audit details %q", entry.Details)
	}
}

func TestEmailChange_RevertKeepsAnOlderSecondStep(t *testing.T) {
	cheapPasswords(t)
	f := newAccountFixture(t)
	_, revert := f.confirmed(t)
	f.vault.data[studioMFAVaultPath(mfaUserID)] = map[string]string{"secret": "the-owners"}
	if w := f.call(http.MethodPost, accountRevertPath, "", `{"token":"`+revert+`"}`); w.Code != http.StatusOK {
		t.Fatalf("revert: %d %s", w.Code, w.Body.String())
	}
	if _, kept := f.vault.data[studioMFAVaultPath(mfaUserID)]; !kept {
		t.Fatal("the owner's own second step lost its secret")
	}
}

// The undo's mail and audit row count every kind of key, token and invite it
// took, and name nothing it did not take.
func TestEmailChange_RevertCountsWhatItTook(t *testing.T) {
	f := newAccountFixture(t)
	_, revert := f.confirmed(t)
	f.changes.took = domain.StudioEmailRevert{TokensEnded: 3, SSHKeysRevoked: 1, ServiceAccountKeysRevoked: 2, StorageKeysRevoked: 1, DeployTokensRevoked: 4, InvitesDropped: 2}
	if w := f.call(http.MethodPost, accountRevertPath, "", `{"token":"`+revert+`"}`); w.Code != http.StatusOK {
		t.Fatalf("revert: %d %s", w.Code, w.Body.String())
	}
	last := f.mail.sent[len(f.mail.sent)-1]
	for _, want := range []string{"2 service account keys", "1 storage key,", "4 site deploy tokens", "2 invites"} {
		if !strings.Contains(last.TextBody, want) || !strings.Contains(last.HTMLBody, want) {
			t.Fatalf("undo notice lacks %q:\n%s", want, last.TextBody)
		}
	}
	entry := f.audit.entries[len(f.audit.entries)-1]
	for _, want := range []string{`"tokensEnded":3`, `"serviceAccountKeysRevoked":2`, `"storageKeysRevoked":1`, `"deployTokensRevoked":4`, `"invitesDropped":2`} {
		if !strings.Contains(entry.Details, want) {
			t.Fatalf("audit details %q lack %s", entry.Details, want)
		}
	}
}

func TestEmailChange_RevertNamesNothingItDidNotTake(t *testing.T) {
	cheapPasswords(t)
	f := newAccountFixture(t)
	_, revert := f.confirmed(t)
	if w := f.call(http.MethodPost, accountRevertPath, "", `{"token":"`+revert+`"}`); w.Code != http.StatusOK {
		t.Fatalf("revert: %d %s", w.Code, w.Body.String())
	}
	last := f.mail.sent[len(f.mail.sent)-1]
	for _, absent := range []string{"service account key", "storage key", "deploy token", "invite"} {
		if strings.Contains(last.TextBody, absent) {
			t.Fatalf("undo notice names %q though nothing went:\n%s", absent, last.TextBody)
		}
	}
}

// The SDK keys the account made live in excalibase-auth, so the undo revokes
// each there once its commit is in, and the mail names them.
func TestEmailChange_RevertRevokesTheSDKKeysTheAccountMade(t *testing.T) {
	cheapPasswords(t)
	f := newAccountFixture(t)
	keys := &fakeSDKKeys{}
	ledger := &fakeRevokeLedger{}
	f.account.SetSDKKeys(NewSDKKeyRevokes(keys, ledger, noProjects{}, &memoryAudit{}))
	_, revert := f.confirmed(t)
	f.changes.took = domain.StudioEmailRevert{MembersRemoved: 1, LogDrainsRemoved: 1, SDKKeys: []domain.SDKKeyMade{
		{ProjectID: "proj-a", OrgSlug: "acme", KeyID: 7, CreatedBy: "u"}, {ProjectID: "proj-b", OrgSlug: "acme", KeyID: 9, CreatedBy: "u"},
	}}
	if w := f.call(http.MethodPost, accountRevertPath, "", `{"token":"`+revert+`"}`); w.Code != http.StatusOK {
		t.Fatalf("revert: %d %s", w.Code, w.Body.String())
	}
	if len(keys.revoked) != 2 || keys.revoked[0] != 7 || keys.revoked[1] != 9 || keys.calls[0] != "revoke acme/proj-a" {
		t.Fatalf("revoked %v via %v", keys.revoked, keys.calls)
	}
	if len(ledger.forgotten) != 2 || len(ledger.delayed) != 0 {
		t.Fatalf("the ledger kept revoked keys: forgotten %v, delayed %v", ledger.forgotten, ledger.delayed)
	}
	last := f.mail.sent[len(f.mail.sent)-1]
	for _, want := range []string{"2 SDK keys", "1 member your account added recently", "1 log drain set up recently"} {
		if !strings.Contains(last.TextBody, want) || !strings.Contains(last.HTMLBody, want) {
			t.Fatalf("undo notice lacks %q:\n%s", want, last.TextBody)
		}
	}
	entry := f.audit.entries[len(f.audit.entries)-1]
	for _, want := range []string{`"sdkKeysRevoked":2`, `"sdkKeysNotRevoked":0`, `"membersRemoved":1`, `"sdkKeyIds":["proj-a/7","proj-b/9"]`} {
		if !strings.Contains(entry.Details, want) {
			t.Fatalf("audit details %q lack %s", entry.Details, want)
		}
	}
}

// A key the auth service would not revoke is not called revoked: the mail tells
// the owner, the audit row counts and names it, and it stays on the ledger for
// the sweep to retry.
func TestEmailChange_RevertNamesSDKKeysItCouldNotRevoke(t *testing.T) {
	cheapPasswords(t)
	for name, keys := range map[string]SDKKeyRevoker{"auth refused": &fakeSDKKeys{revokeErr: errors.New("auth down")}, "no auth service": nil} {
		t.Run(name, func(t *testing.T) {
			f := newAccountFixture(t)
			ledger := &fakeRevokeLedger{}
			f.account.SetSDKKeys(NewSDKKeyRevokes(keys, ledger, noProjects{}, &memoryAudit{}))
			_, revert := f.confirmed(t)
			f.changes.took = domain.StudioEmailRevert{SDKKeys: []domain.SDKKeyMade{{ProjectID: "proj-a", OrgSlug: "acme", KeyID: 7, CreatedBy: "u"}}}
			if w := f.call(http.MethodPost, accountRevertPath, "", `{"token":"`+revert+`"}`); w.Code != http.StatusOK {
				t.Fatalf("revert: %d %s", w.Code, w.Body.String())
			}
			f.mustNameOneUnrevokedKey(t, ledger)
		})
	}
}

// mustNameOneUnrevokedKey checks the mail, the audit row and the ledger after an undo whose one SDK key auth did not revoke.
func (f *accountFixture) mustNameOneUnrevokedKey(t *testing.T, ledger *fakeRevokeLedger) {
	t.Helper()
	last := f.mail.sent[len(f.mail.sent)-1]
	if strings.Contains(last.TextBody, "1 SDK key,") || strings.Contains(last.TextBody, "1 SDK key.") ||
		!strings.Contains(last.TextBody, "1 SDK key could not be revoked yet; that is retried until it succeeds") {
		t.Fatalf("undo notice misstates the SDK key:\n%s", last.TextBody)
	}
	if entry := f.audit.entries[len(f.audit.entries)-1]; !strings.Contains(entry.Details, `"sdkKeysNotRevoked":1`) || !strings.Contains(entry.Details, `"sdkKeyIds":["proj-a/7"]`) {
		t.Fatalf("audit details %q", entry.Details)
	}
	if len(ledger.forgotten) != 0 || len(ledger.delayed) != 1 {
		t.Fatalf("a key auth did not revoke left the ledger: forgotten %v, delayed %v", ledger.forgotten, ledger.delayed)
	}
}
