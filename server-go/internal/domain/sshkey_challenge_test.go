package domain

import (
	"bytes"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"
)

const (
	challengeTestUser        = "0123456789abcdef0123456789abcdef"
	challengeTestFingerprint = "SHA256:nThbg6kXUpJWGl7E1IGOCspRomTxdCARLviKw6E5SY8"
)

var challengeTestExpiry = time.Date(2026, 12, 7, 10, 10, 0, 0, time.UTC)

func challengeNonce(fill byte) []byte { return bytes.Repeat([]byte{fill}, SSHKeyChallengeNonceBytes) }

func TestNewSSHKeyChallenge_BindsUserKeyAndExpiry(t *testing.T) {
	got, err := NewSSHKeyChallenge(challengeNonce(0xab), challengeTestUser, challengeTestFingerprint, challengeTestExpiry)
	if err != nil {
		t.Fatal(err)
	}
	want := "excalibase-ssh-key-add:v1:" + strings.Repeat("ab", 32) + ":" + challengeTestUser + ":1796638200:" + challengeTestFingerprint
	if got != want {
		t.Fatalf("challenge = %q, want %q", got, want)
	}
	if len(got) < MinSSHChallengeBytes {
		t.Fatalf("challenge of %d bytes is shorter than the verifier accepts", len(got))
	}
}

// The user writes the challenge to a file with printf '%s' '<challenge>', so it
// must hold nothing a shell or printf could change.
func TestNewSSHKeyChallenge_IsSafeInsideSingleQuotes(t *testing.T) {
	got, err := NewSSHKeyChallenge(challengeNonce(1), "user_A-1", challengeTestFingerprint, challengeTestExpiry)
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^[A-Za-z0-9+/:_-]+$`).MatchString(got) {
		t.Fatalf("challenge %q has a character outside the safe set", got)
	}
}

func TestNewSSHKeyChallenge_DiffersByEveryBoundPart(t *testing.T) {
	base, _ := NewSSHKeyChallenge(challengeNonce(1), challengeTestUser, challengeTestFingerprint, challengeTestExpiry)
	others := map[string]func() (string, error){
		"nonce": func() (string, error) {
			return NewSSHKeyChallenge(challengeNonce(2), challengeTestUser, challengeTestFingerprint, challengeTestExpiry)
		},
		"user": func() (string, error) {
			return NewSSHKeyChallenge(challengeNonce(1), "another-user", challengeTestFingerprint, challengeTestExpiry)
		},
		"key": func() (string, error) {
			return NewSSHKeyChallenge(challengeNonce(1), challengeTestUser, "SHA256:other", challengeTestExpiry)
		},
		"expiry": func() (string, error) {
			return NewSSHKeyChallenge(challengeNonce(1), challengeTestUser, challengeTestFingerprint, challengeTestExpiry.Add(time.Second))
		},
	}
	for name, build := range others {
		got, err := build()
		if err != nil || got == base {
			t.Errorf("changing the %s left the challenge the same (%v)", name, err)
		}
	}
}

func TestNewSSHKeyChallenge_RefusesWhatItCannotBind(t *testing.T) {
	cases := map[string]struct {
		nonce       []byte
		user        string
		fingerprint string
		expiry      time.Time
	}{
		"short nonce":            {challengeNonce(1)[:31], challengeTestUser, challengeTestFingerprint, challengeTestExpiry},
		"long nonce":             {append(challengeNonce(1), 1), challengeTestUser, challengeTestFingerprint, challengeTestExpiry},
		"no user":                {challengeNonce(1), "", challengeTestFingerprint, challengeTestExpiry},
		"user with a quote":      {challengeNonce(1), "u'1", challengeTestFingerprint, challengeTestExpiry},
		"user with a separator":  {challengeNonce(1), "u:1", challengeTestFingerprint, challengeTestExpiry},
		"user with a newline":    {challengeNonce(1), "u\n1", challengeTestFingerprint, challengeTestExpiry},
		"no fingerprint":         {challengeNonce(1), challengeTestUser, "", challengeTestExpiry},
		"fingerprint not sha256": {challengeNonce(1), challengeTestUser, "MD5:aa:bb", challengeTestExpiry},
		"fingerprint with space": {challengeNonce(1), challengeTestUser, "SHA256:ab cd", challengeTestExpiry},
		"fingerprint with quote": {challengeNonce(1), challengeTestUser, "SHA256:ab'cd", challengeTestExpiry},
		"no expiry":              {challengeNonce(1), challengeTestUser, challengeTestFingerprint, time.Time{}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := NewSSHKeyChallenge(tc.nonce, tc.user, tc.fingerprint, tc.expiry)
			if !errors.Is(err, ErrInvalidSSHChallenge) || got != "" {
				t.Fatalf("got %q, %v", got, err)
			}
		})
	}
}

// A proof made for one account's challenge is no proof for another's.
func TestSSHKeyChallenge_ASignatureForOneUserFailsForAnother(t *testing.T) {
	signer, pub := newEd25519Key(t)
	mine, _ := NewSSHKeyChallenge(challengeNonce(1), "user-a", challengeTestFingerprint, challengeTestExpiry)
	theirs, _ := NewSSHKeyChallenge(challengeNonce(1), "user-b", challengeTestFingerprint, challengeTestExpiry)
	signature := signSSHSIG(t, signer, "", []byte(mine))
	if err := VerifySSHKeyOwnership(signature, []byte(mine), pub); err != nil {
		t.Fatalf("own challenge: %v", err)
	}
	if err := VerifySSHKeyOwnership(signature, []byte(theirs), pub); !errors.Is(err, ErrInvalidSSHSignature) {
		t.Fatalf("another user's challenge: %v", err)
	}
}

func TestSSHKeyChallengeTTLIsTenMinutes(t *testing.T) {
	if SSHKeyChallengeTTL != 10*time.Minute {
		t.Fatalf("ttl = %s", SSHKeyChallengeTTL)
	}
}

func TestSSHKeyConfirmAndReminderWindows(t *testing.T) {
	if SSHKeyConfirmTTL != 30*time.Minute {
		t.Fatalf("confirm ttl = %s", SSHKeyConfirmTTL)
	}
	if SSHKeyExpiryFirstReminderDays != 14 || SSHKeyExpiryLastReminderDays != 3 {
		t.Fatalf("reminders at %d and %d days", SSHKeyExpiryFirstReminderDays, SSHKeyExpiryLastReminderDays)
	}
}
