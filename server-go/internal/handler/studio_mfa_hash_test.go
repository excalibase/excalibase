package handler

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/totp"
)

// shippedHashRecovery is what the server uses.
var shippedHashRecovery = hashRecovery

// The slow hash took most of this package's test time, ten codes for every enrolment.
func init() {
	hashRecovery = func(userID, code string) string {
		sum := sha256.Sum256([]byte(userID + ":" + totp.NormaliseRecovery(code)))
		return hex.EncodeToString(sum[:])
	}
}

func TestTheServerHashesRecoveryCodesSlowly(t *testing.T) {
	const user, code = "u1", "ABCDE-FGHJK"
	if shippedHashRecovery(user, code) != totp.HashRecovery(user, code) || hashRecovery(user, code) == totp.HashRecovery(user, code) {
		t.Error("the server must keep totp.HashRecovery, and only the tests may replace it")
	}
}
