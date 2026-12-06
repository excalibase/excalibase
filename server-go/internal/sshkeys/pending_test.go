package sshkeys

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"regexp"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// An account with no password proves the key the same way, but the key waits
// outside the keys table until the mailed link is used.
func TestAddPending_HoldsTheProvenKeyUntilTheLinkIsUsed(t *testing.T) {
	h := newAddHarness()
	req, _ := validAdd(t, h)
	parsed, _ := domain.ParseSSHPublicKey(req.PublicKey)
	key, token, err := h.service.AddPending(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(token) {
		t.Fatalf("token = %q", token)
	}
	if len(h.store.created) != 0 {
		t.Fatal("the key is active before the link was used")
	}
	record := h.store.pending[tokenHash(token)]
	if record == nil || len(h.store.pending) != 1 {
		t.Fatalf("the store holds something other than the token's sha256: %+v", h.store.pending)
	}
	if record.Key != *key || key.UserID != addUser || key.Fingerprint != parsed.Fingerprint || key.PublicKey != parsed.PublicKey ||
		key.Name != "laptop" || !ValidID(key.ID) || !record.CreatedAt.Equal(addNow) || !record.ConfirmBy.Equal(addNow.Add(domain.SSHKeyConfirmTTL)) {
		t.Fatalf("record = %+v", record)
	}
}

func TestAddPending_RefusesWhatAddRefusesAndBurnsTheChallenge(t *testing.T) {
	for name, tc := range refusedAdds {
		if name == "a key already active for someone" {
			continue // only known when the link is used
		}
		t.Run(name, func(t *testing.T) {
			h := newAddHarness()
			req := tc.arrange(t, h)
			key, token, err := h.service.AddPending(context.Background(), req)
			if key != nil || token != "" || err != ErrCannotAdd || len(h.store.pending) != 0 {
				t.Fatalf("got %+v, %q, %v", key, token, err)
			}
		})
	}
	h := newAddHarness()
	req, _ := validAdd(t, h)
	if _, _, err := h.service.AddPending(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.service.AddPending(context.Background(), req); err != ErrCannotAdd {
		t.Fatalf("the challenge worked twice: %v", err)
	}
}

func pendingToken(t *testing.T, h *addHarness) string {
	t.Helper()
	req, _ := validAdd(t, h)
	_, token, err := h.service.AddPending(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func TestConfirm_ActivatesTheKeyOnce(t *testing.T) {
	h := newAddHarness()
	token := pendingToken(t, h)
	h.now = addNow.Add(29 * time.Minute)
	key, err := h.service.Confirm(context.Background(), addUser, token)
	if err != nil {
		t.Fatal(err)
	}
	if len(h.store.created) != 1 || h.store.created[0] != key || key.UserID != addUser || !key.CreatedAt.Equal(h.now) ||
		key.ExpiresAt == nil || !key.ExpiresAt.Equal(addNow.AddDate(1, 0, 0)) {
		t.Fatalf("key = %+v", key)
	}
	if _, err := h.service.Confirm(context.Background(), addUser, token); !errors.Is(err, ErrCannotAdd) {
		t.Fatalf("the link worked twice: %v", err)
	}
}

func TestConfirm_Refusals(t *testing.T) {
	cases := map[string]func(h *addHarness, token string) (string, string){
		"another user's link": func(_ *addHarness, token string) (string, string) { return addOtherUser, token },
		"an unknown token":    func(_ *addHarness, _ string) (string, string) { return addUser, "00" },
		"an empty token":      func(_ *addHarness, _ string) (string, string) { return addUser, "" },
		"an expired link": func(h *addHarness, token string) (string, string) {
			h.now = addNow.Add(domain.SSHKeyConfirmTTL)
			return addUser, token
		},
		"a key that became active for someone meanwhile": func(h *addHarness, token string) (string, string) {
			h.store.createErr = ErrKeyInUse
			return addUser, token
		},
	}
	for name, arrange := range cases {
		t.Run(name, func(t *testing.T) {
			h := newAddHarness()
			userID, token := arrange(h, pendingToken(t, h))
			key, err := h.service.Confirm(context.Background(), userID, token)
			if key != nil || !errors.Is(err, ErrCannotAdd) || err.Error() != ErrCannotAdd.Error() || len(h.store.created) != 0 {
				t.Fatalf("got %+v, %v", key, err)
			}
		})
	}
}

func TestConfirm_PassesLimitsAndStoreFailuresOnAsThemselves(t *testing.T) {
	down := errors.New("db down")
	h := newAddHarness()
	token := pendingToken(t, h)
	h.store.createErr = domain.ErrSSHKeyLimit
	if _, err := h.service.Confirm(context.Background(), addUser, token); !errors.Is(err, domain.ErrSSHKeyLimit) {
		t.Fatalf("limit: %v", err)
	}
	h = newAddHarness()
	token = pendingToken(t, h)
	h.store.pendingErr = down
	if _, err := h.service.Confirm(context.Background(), addUser, token); !errors.Is(err, down) || errors.Is(err, ErrCannotAdd) {
		t.Fatalf("store down: %v", err)
	}
	h = newAddHarness()
	req, _ := validAdd(t, h)
	h.store.pendingErr = down
	if _, _, err := h.service.AddPending(context.Background(), req); !errors.Is(err, down) {
		t.Fatalf("store pending down: %v", err)
	}
}

type recordingExpiry struct {
	sent []ExpiryReminder
}

func (r *recordingExpiry) KeyExpiring(_ context.Context, reminder ExpiryReminder) {
	r.sent = append(r.sent, reminder)
}

func TestSweeper_MailsTheExpiryRemindersItClaims(t *testing.T) {
	expires := time.Now().Add(72 * time.Hour)
	store := &fakeStore{reminders: []ExpiryReminder{
		{Email: "a@example.test", DaysLeft: 14, Key: Key{ID: "k1", ExpiresAt: &expires}},
		{Email: "b@example.test", DaysLeft: 3, Key: Key{ID: "k2", ExpiresAt: &expires}},
	}}
	mail := &recordingExpiry{}
	sweeper := NewSweeper(store, time.Hour)
	sweeper.SetExpiryNotifier(mail)
	sweeper.sweep(context.Background())
	if len(mail.sent) != 2 || mail.sent[0].Key.ID != "k1" || mail.sent[1].DaysLeft != 3 {
		t.Fatalf("sent = %+v", mail.sent)
	}
	if len(store.pendingPurged) != 1 {
		t.Fatalf("old pending keys purged %d times", len(store.pendingPurged))
	}
}

// Without a mailer nothing is claimed: a claimed reminder is never sent again.
func TestSweeper_ClaimsNoRemindersWithoutAMailer(t *testing.T) {
	store := &fakeStore{reminders: []ExpiryReminder{{Email: "a@example.test"}}}
	NewSweeper(store, time.Hour).sweep(context.Background())
	if store.remindCalls != 0 {
		t.Fatal("reminders were claimed with nobody to send them")
	}
}

func TestSweeper_SurvivesAFailedReminderClaim(t *testing.T) {
	store := &fakeStore{remindErr: errors.New("db down")}
	sweeper := NewSweeper(store, time.Hour)
	mail := &recordingExpiry{}
	sweeper.SetExpiryNotifier(mail)
	sweeper.sweep(context.Background())
	if store.sweepCalls != 1 || len(mail.sent) != 0 {
		t.Fatalf("sweeps %d, mails %d", store.sweepCalls, len(mail.sent))
	}
}

// A token that matches nothing is told apart from a real link that was
// refused, so only the second is worth an audit entry. Both read the same.
func TestConfirm_AnUnknownTokenIsMarkedAsSuchAndReadsTheSame(t *testing.T) {
	h := newAddHarness()
	token := pendingToken(t, h)
	_, unknown := h.service.Confirm(context.Background(), addUser, "00")
	_, foreign := h.service.Confirm(context.Background(), addOtherUser, token)
	h.now = addNow.Add(domain.SSHKeyConfirmTTL)
	_, late := h.service.Confirm(context.Background(), addUser, token)
	for name, err := range map[string]error{"unknown": unknown, "another user's": foreign} {
		if !errors.Is(err, ErrUnknownLink) || !errors.Is(err, ErrCannotAdd) || err.Error() != ErrCannotAdd.Error() {
			t.Errorf("%s: %v", name, err)
		}
	}
	if errors.Is(late, ErrUnknownLink) || !errors.Is(late, ErrCannotAdd) {
		t.Fatalf("a real link that ran out: %v", late)
	}
}
