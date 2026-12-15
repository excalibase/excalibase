package sshkeys

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/testutil/sshsigtest"
	"golang.org/x/crypto/ssh"
)

const (
	addUser      = "user-a"
	addOtherUser = "user-b"
)

var addNow = time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

type addHarness struct {
	store   *fakeStore
	service *Service
	now     time.Time
}

func newAddHarness() *addHarness {
	h := &addHarness{store: &fakeStore{}, now: addNow}
	h.service = NewService(h.store)
	h.service.now = func() time.Time { return h.now }
	return h
}

func (h *addHarness) challenge(t *testing.T, userID, line string) *Challenge {
	t.Helper()
	challenge, err := h.service.NewChallenge(context.Background(), userID, line)
	if err != nil {
		t.Fatalf("new challenge: %v", err)
	}
	return challenge
}

func proof(t *testing.T, signer ssh.Signer, challenge string) string {
	t.Helper()
	return sshsigtest.Sign(t, signer, domain.SSHKeyAddNamespace, []byte(challenge))
}

func TestNewChallenge_StoresOnlyAHashBoundToUserAndKey(t *testing.T) {
	h := newAddHarness()
	_, line := sshsigtest.NewKey(t)
	parsed, _ := domain.ParseSSHPublicKey(line)
	got := h.challenge(t, addUser, line+" me@laptop")

	if got.Fingerprint != parsed.Fingerprint || !got.ExpiresAt.Equal(addNow.Add(10*time.Minute)) {
		t.Fatalf("challenge = %+v", got)
	}
	if !strings.Contains(got.Text, ":"+addUser+":") || !strings.HasSuffix(got.Text, ":"+parsed.Fingerprint) {
		t.Fatalf("the text does not name the user and the key: %q", got.Text)
	}
	if len(h.store.challenges) != 1 {
		t.Fatalf("stored %d challenges", len(h.store.challenges))
	}
	sum := sha256.Sum256([]byte(got.Text))
	record := h.store.challenges[hex.EncodeToString(sum[:])]
	if record == nil {
		t.Fatal("the store holds something other than the challenge's sha256")
	}
	if record.UserID != addUser || record.Fingerprint != parsed.Fingerprint || !record.CreatedAt.Equal(addNow) || !record.ExpiresAt.Equal(got.ExpiresAt) {
		t.Fatalf("record = %+v", record)
	}
}

func TestNewChallenge_IsRandomPerCall(t *testing.T) {
	h := newAddHarness()
	_, line := sshsigtest.NewKey(t)
	first := h.challenge(t, addUser, line).Text
	second := h.challenge(t, addUser, line).Text
	if first == second {
		t.Fatal("two challenges for the same key are the same text")
	}
}

func TestNewChallenge_RefusesAKeyThatCouldNeverBeRegistered(t *testing.T) {
	h := newAddHarness()
	_, line := sshsigtest.NewKey(t)
	for name, input := range map[string]string{"empty": "", "garbage": "not a key", "with an option": `command="id" ` + line} {
		if _, err := h.service.NewChallenge(context.Background(), addUser, input); !errors.Is(err, domain.ErrInvalidSSHKey) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if len(h.store.challenges) != 0 {
		t.Fatal("a challenge was stored for a refused key")
	}
}

func TestNewChallenge_PassesTheHourBudgetOn(t *testing.T) {
	h := newAddHarness()
	h.store.issueErr = domain.ErrSSHKeyLimit
	_, line := sshsigtest.NewKey(t)
	if _, err := h.service.NewChallenge(context.Background(), addUser, line); !errors.Is(err, domain.ErrSSHKeyLimit) {
		t.Fatalf("err = %v", err)
	}
}

func TestNewChallenge_FailsWithoutRandomness(t *testing.T) {
	h := newAddHarness()
	h.service.random = func([]byte) (int, error) { return 0, errors.New("no entropy") }
	_, line := sshsigtest.NewKey(t)
	if _, err := h.service.NewChallenge(context.Background(), addUser, line); err == nil || len(h.store.challenges) != 0 {
		t.Fatalf("err = %v, stored %d", err, len(h.store.challenges))
	}
}

func TestAdd_RegistersTheKeyTheCallerProvedTheyHold(t *testing.T) {
	h := newAddHarness()
	signer, line := sshsigtest.NewKey(t)
	parsed, _ := domain.ParseSSHPublicKey(line)
	challenge := h.challenge(t, addUser, line)
	h.now = addNow.Add(9 * time.Minute)

	key, err := h.service.Add(context.Background(), AddRequest{UserID: addUser, PublicKey: line + " comment", Name: "  laptop  ",
		Challenge: challenge.Text, Signature: proof(t, signer, challenge.Text)})
	if err != nil {
		t.Fatal(err)
	}
	if len(h.store.created) != 1 || h.store.created[0] != key {
		t.Fatalf("created = %+v", h.store.created)
	}
	wantExpiry := h.now.AddDate(1, 0, 0)
	if !ValidID(key.ID) || key.UserID != addUser || key.Name != "laptop" || key.Algorithm != ssh.KeyAlgoED25519 ||
		key.PublicKey != parsed.PublicKey || key.Fingerprint != parsed.Fingerprint || !key.CreatedAt.Equal(h.now) ||
		key.ExpiresAt == nil || !key.ExpiresAt.Equal(wantExpiry) || key.RevokedAt != nil {
		t.Fatalf("key = %+v", key)
	}
}

type refusedAdd struct {
	arrange func(t *testing.T, h *addHarness) AddRequest
}

func validAdd(t *testing.T, h *addHarness) (AddRequest, ssh.Signer) {
	t.Helper()
	signer, line := sshsigtest.NewKey(t)
	challenge := h.challenge(t, addUser, line)
	return AddRequest{UserID: addUser, PublicKey: line, Name: "laptop", Challenge: challenge.Text,
		Signature: proof(t, signer, challenge.Text)}, signer
}

var refusedAdds = map[string]refusedAdd{
	"a challenge that was never issued": {func(t *testing.T, h *addHarness) AddRequest {
		req, signer := validAdd(t, h)
		req.Challenge = strings.Replace(req.Challenge, ":v1:", ":v1:0", 1)
		req.Signature = proof(t, signer, req.Challenge)
		return req
	}},
	"another user's challenge": {func(t *testing.T, h *addHarness) AddRequest {
		req, _ := validAdd(t, h)
		req.UserID = addOtherUser
		return req
	}},
	"an expired challenge": {func(t *testing.T, h *addHarness) AddRequest {
		req, _ := validAdd(t, h)
		h.now = addNow.Add(10 * time.Minute)
		return req
	}},
	"a challenge issued for another key": {func(t *testing.T, h *addHarness) AddRequest {
		req, _ := validAdd(t, h)
		signer, line := sshsigtest.NewKey(t)
		req.PublicKey, req.Signature = line, proof(t, signer, req.Challenge)
		return req
	}},
	"a signature by another key": {func(t *testing.T, h *addHarness) AddRequest {
		req, _ := validAdd(t, h)
		signer, _ := sshsigtest.NewKey(t)
		req.Signature = proof(t, signer, req.Challenge)
		return req
	}},
	"a signature over the challenge with a newline": {func(t *testing.T, h *addHarness) AddRequest {
		req, signer := validAdd(t, h)
		req.Signature = proof(t, signer, req.Challenge+"\n")
		return req
	}},
	"a signature under another namespace": {func(t *testing.T, h *addHarness) AddRequest {
		req, signer := validAdd(t, h)
		req.Signature = sshsigtest.Sign(t, signer, "file", []byte(req.Challenge))
		return req
	}},
	"no signature": {func(t *testing.T, h *addHarness) AddRequest {
		req, _ := validAdd(t, h)
		req.Signature = ""
		return req
	}},
	"a key that does not parse": {func(t *testing.T, h *addHarness) AddRequest {
		req, _ := validAdd(t, h)
		req.PublicKey = "ssh-ed25519 AAAA"
		return req
	}},
	"a key already active for someone": {func(t *testing.T, h *addHarness) AddRequest {
		req, _ := validAdd(t, h)
		h.store.createErr = ErrKeyInUse
		return req
	}},
}

// Every refusal about the key, the proof or the challenge is one error with
// one text: the API is no oracle for whether a key is registered or by whom.
func TestAdd_EveryKeyRefusalIsTheSameError(t *testing.T) {
	for name, tc := range refusedAdds {
		t.Run(name, func(t *testing.T) {
			h := newAddHarness()
			req := tc.arrange(t, h)
			key, err := h.service.Add(context.Background(), req)
			if key != nil || err != ErrCannotAdd {
				t.Fatalf("got %+v, %v; want exactly ErrCannotAdd", key, err)
			}
			if name != "a key already active for someone" && len(h.store.created) != 0 {
				t.Fatalf("a refused add reached the store: %+v", h.store.created)
			}
		})
	}
}

func TestAdd_AFailedAttemptBurnsTheChallenge(t *testing.T) {
	h := newAddHarness()
	req, _ := validAdd(t, h)
	good := req.Signature
	other, _ := sshsigtest.NewKey(t)
	req.Signature = proof(t, other, req.Challenge)
	if _, err := h.service.Add(context.Background(), req); err != ErrCannotAdd {
		t.Fatalf("bad proof: %v", err)
	}
	req.Signature = good
	if _, err := h.service.Add(context.Background(), req); err != ErrCannotAdd {
		t.Fatalf("the challenge survived a failed attempt: %v", err)
	}
}

func TestAdd_AChallengeWorksOnce(t *testing.T) {
	h := newAddHarness()
	req, _ := validAdd(t, h)
	if _, err := h.service.Add(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if _, err := h.service.Add(context.Background(), req); err != ErrCannotAdd {
		t.Fatalf("replay: %v", err)
	}
	if len(h.store.created) != 1 {
		t.Fatalf("created %d keys", len(h.store.created))
	}
}

// A bad name or expiry is the caller's typo, not an attempt on the key: it is
// said plainly and the challenge is kept.
func TestAdd_ABadNameOrExpiryIsSaidAndKeepsTheChallenge(t *testing.T) {
	past := addNow.Add(-time.Second)
	future := addNow.Add(time.Hour)
	cases := map[string]func(*AddRequest){
		"empty name":           func(r *AddRequest) { r.Name = "  " },
		"control char in name": func(r *AddRequest) { r.Name = "lap\x1btop" },
		"expiry in the past":   func(r *AddRequest) { r.ExpiresAt = &past },
		"expiry now":           func(r *AddRequest) { now := addNow; r.ExpiresAt = &now },
		"expiry and no expiry": func(r *AddRequest) { r.ExpiresAt, r.NoExpiry = &future, true },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			h := newAddHarness()
			req, _ := validAdd(t, h)
			broken := req
			change(&broken)
			if _, err := h.service.Add(context.Background(), broken); !errors.Is(err, domain.ErrInvalidSSHKey) {
				t.Fatalf("err = %v", err)
			}
			if _, err := h.service.Add(context.Background(), req); err != nil {
				t.Fatalf("the challenge was burned by a typo: %v", err)
			}
		})
	}
}

func TestAdd_ExpiryIsOneYearUnlessTheCallerChooses(t *testing.T) {
	custom := addNow.Add(48 * time.Hour)
	cases := map[string]struct {
		change func(*AddRequest)
		want   *time.Time
	}{
		"chosen": {func(r *AddRequest) { r.ExpiresAt = &custom }, &custom},
		"never":  {func(r *AddRequest) { r.NoExpiry = true }, nil},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			h := newAddHarness()
			req, _ := validAdd(t, h)
			tc.change(&req)
			key, err := h.service.Add(context.Background(), req)
			if err != nil {
				t.Fatal(err)
			}
			if (tc.want == nil) != (key.ExpiresAt == nil) || (tc.want != nil && !key.ExpiresAt.Equal(*tc.want)) {
				t.Fatalf("expires = %v, want %v", key.ExpiresAt, tc.want)
			}
		})
	}
}

func TestAdd_PassesLimitsAndStoreFailuresOnAsThemselves(t *testing.T) {
	down := errors.New("db down")
	for name, tc := range map[string]struct {
		set  func(*fakeStore)
		want error
	}{
		"key limit":   {func(f *fakeStore) { f.createErr = domain.ErrSSHKeyLimit }, domain.ErrSSHKeyLimit},
		"create down": {func(f *fakeStore) { f.createErr = down }, down},
		"burn down":   {func(f *fakeStore) { f.burnErr = down }, down},
	} {
		t.Run(name, func(t *testing.T) {
			h := newAddHarness()
			req, _ := validAdd(t, h)
			tc.set(h.store)
			if _, err := h.service.Add(context.Background(), req); !errors.Is(err, tc.want) || errors.Is(err, ErrCannotAdd) {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func TestSweeperPurgesOldChallenges(t *testing.T) {
	store := &fakeStore{}
	sweeper := NewSweeper(store, time.Hour)
	before := time.Now().UTC()
	sweeper.sweep(context.Background())
	store.mu.Lock()
	defer store.mu.Unlock()
	if len(store.purgedBefore) != 1 {
		t.Fatalf("purges = %d", len(store.purgedBefore))
	}
	cutoff := store.purgedBefore[0]
	if cutoff.Before(before.Add(-challengeRetention)) || cutoff.After(time.Now().UTC().Add(-challengeRetention)) {
		t.Fatalf("the purge cutoff %s is not %s ago", cutoff, challengeRetention)
	}
	if challengeRetention < time.Hour+domain.SSHKeyChallengeTTL {
		t.Fatalf("retention %s is shorter than the budget hour plus a challenge's life", challengeRetention)
	}
}

func TestSweeperPurgesTombstonesOfDeletedUsersOnlyAfterTheRetention(t *testing.T) {
	store := &fakeStore{}
	before := time.Now().UTC()
	NewSweeper(store, time.Hour).sweep(context.Background())
	store.mu.Lock()
	defer store.mu.Unlock()
	if len(store.tombstonePurges) != 1 {
		t.Fatalf("tombstone purges = %d", len(store.tombstonePurges))
	}
	cutoff := store.tombstonePurges[0]
	if cutoff.Before(before.Add(-tombstoneRetention)) || cutoff.After(time.Now().UTC().Add(-tombstoneRetention)) {
		t.Fatalf("the cutoff %s is not %s ago", cutoff, tombstoneRetention)
	}
	const largestBastionStale = 86400 * time.Second
	if tombstoneRetention < 2*largestBastionStale {
		t.Fatalf("retention %s is not a safe multiple of the longest staleness the bastion accepts (%s)", tombstoneRetention, largestBastionStale)
	}
}

func TestSweeperStillRevokesWhenThePurgeOfTombstonesFails(t *testing.T) {
	store := &fakeStore{tombstoneErr: errors.New("db down")}
	NewSweeper(store, time.Hour).sweep(context.Background())
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.sweepCalls != 1 {
		t.Fatalf("sweeps = %d", store.sweepCalls)
	}
}

func TestSweeperStillRevokesWhenThePurgeFails(t *testing.T) {
	store := &fakeStore{purgeErr: errors.New("db down")}
	NewSweeper(store, time.Hour).sweep(context.Background())
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.sweepCalls != 1 {
		t.Fatalf("sweeps = %d", store.sweepCalls)
	}
}

func TestCheckAdd_SaysABadNameOrExpiryWithoutTouchingTheStore(t *testing.T) {
	past := addNow.Add(-time.Second)
	future := addNow.Add(time.Hour)
	h := newAddHarness()
	h.store.burnErr = errors.New("the store must not be asked")
	for name, tc := range map[string]struct {
		req AddRequest
		ok  bool
	}{
		"fine":                 {AddRequest{Name: "laptop"}, true},
		"fine with an expiry":  {AddRequest{Name: "laptop", ExpiresAt: &future}, true},
		"fine with no expiry":  {AddRequest{Name: "laptop", NoExpiry: true}, true},
		"empty name":           {AddRequest{Name: " "}, false},
		"expiry in the past":   {AddRequest{Name: "laptop", ExpiresAt: &past}, false},
		"expiry and no expiry": {AddRequest{Name: "laptop", ExpiresAt: &future, NoExpiry: true}, false},
	} {
		err := h.service.CheckAdd(tc.req)
		if tc.ok != (err == nil) || (!tc.ok && !errors.Is(err, domain.ErrInvalidSSHKey)) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
