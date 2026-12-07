package domain

import (
	"encoding/hex"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Adding an SSH key (EXC-966) takes proof that the caller holds its private
// half: they sign a one-time challenge that names their account, the key and
// when it runs out, so a signature made for one account or key proves nothing
// for another.

const (
	// SSHKeyChallengeTTL is how long a challenge can be answered.
	SSHKeyChallengeTTL = 10 * time.Minute
	// SSHKeyChallengeNonceBytes is the random part of a challenge.
	SSHKeyChallengeNonceBytes = 32

	sshChallengePrefix = SSHKeyAddNamespace + ":v1"

	// SSHKeyConfirmTTL is how long the mailed link of an account with no
	// password can activate the key it proved.
	SSHKeyConfirmTTL = 30 * time.Minute
	// A key's owner is reminded this many days before it expires, twice.
	SSHKeyExpiryFirstReminderDays = 14
	SSHKeyExpiryLastReminderDays  = 3
)

// ErrInvalidSSHChallenge is a challenge that cannot be built from its parts.
var ErrInvalidSSHChallenge = errors.New("invalid ssh key challenge")

// The user writes the challenge to a file with printf '%s' '<challenge>', so
// every part is held to characters a shell leaves alone inside single quotes.
var (
	sshChallengeUserID      = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
	sshChallengeFingerprint = regexp.MustCompile(`^SHA256:[A-Za-z0-9+/]{1,128}$`)
)

// NewSSHKeyChallenge is the text to sign: the random nonce, the user, the
// expiry and the key's fingerprint, in that order.
func NewSSHKeyChallenge(nonce []byte, userID, fingerprint string, expiresAt time.Time) (string, error) {
	if len(nonce) != SSHKeyChallengeNonceBytes || expiresAt.IsZero() ||
		!sshChallengeUserID.MatchString(userID) || !sshChallengeFingerprint.MatchString(fingerprint) {
		return "", ErrInvalidSSHChallenge
	}
	return strings.Join([]string{
		sshChallengePrefix, hex.EncodeToString(nonce), userID, strconv.FormatInt(expiresAt.Unix(), 10), fingerprint,
	}, ":"), nil
}
