// Package totp is RFC 6238 time-based one-time passwords (SHA-1, six digits,
// thirty-second steps, the profile every authenticator app speaks) plus the
// single-use recovery codes that stand in for a lost device.
package totp

import (
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // RFC 6238's default; authenticator apps ignore any other algorithm
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"net/url"
	"strings"
	"time"
)

const (
	stepSeconds  = 30
	digits       = 6
	secretBytes  = 20
	recoveryHalf = 5
	// recoveryAlphabet leaves out 0, 1, I, L, O and U so a code read off paper
	// cannot be mistyped.
	recoveryAlphabet = "ABCDEFGHJKMNPQRSTVWXYZ23456789"
)

var base32NoPad = base32.StdEncoding.WithPadding(base32.NoPadding)

// NewSecret returns a fresh shared secret, base32 as authenticator apps expect.
func NewSecret() (string, error) {
	raw := make([]byte, secretBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("totp secret: %w", err)
	}
	return base32NoPad.EncodeToString(raw), nil
}

// Code is the code the secret yields at the given time.
func Code(secret string, at time.Time) (string, error) {
	return codeAtStep(secret, at.Unix()/stepSeconds)
}

func codeAtStep(secret string, step int64) (string, error) {
	key, err := base32NoPad.DecodeString(strings.ToUpper(strings.TrimRight(secret, "=")))
	if err != nil {
		return "", fmt.Errorf("totp secret is not base32")
	}
	var counter [8]byte
	binary.BigEndian.PutUint64(counter[:], uint64(step))
	mac := hmac.New(sha1.New, key)
	mac.Write(counter[:])
	sum := mac.Sum(nil)
	offset := sum[len(sum)-1] & 0x0f
	value := binary.BigEndian.Uint32(sum[offset:offset+4]) & 0x7fffffff
	return fmt.Sprintf("%0*d", digits, value%1000000), nil
}

// Verify checks a typed code against the step now and its two neighbours, to
// forgive a slow clock. It accepts only a step later than lastStep, so a code
// seen once never works again; the step that matched is returned for the
// caller to remember.
func Verify(secret, code string, now time.Time, lastStep int64) (int64, bool) {
	code = strings.ReplaceAll(code, " ", "")
	if len(code) != digits {
		return 0, false
	}
	current := now.Unix() / stepSeconds
	matched := int64(0)
	for _, step := range []int64{current - 1, current, current + 1} {
		want, err := codeAtStep(secret, step)
		if err != nil {
			return 0, false
		}
		// Every candidate is compared, so the time taken names no step.
		if subtle.ConstantTimeCompare([]byte(want), []byte(code)) == 1 && step > lastStep {
			matched = step
		}
	}
	return matched, matched != 0
}

// URI is the otpauth link a QR code carries.
func URI(issuer, account, secret string) string {
	label := url.PathEscape(issuer) + ":" + url.PathEscape(account)
	query := url.Values{}
	query.Set("secret", secret)
	query.Set("issuer", issuer)
	query.Set("algorithm", "SHA1")
	query.Set("digits", fmt.Sprint(digits))
	query.Set("period", fmt.Sprint(stepSeconds))
	return "otpauth://totp/" + label + "?" + query.Encode()
}

// NewRecoveryCodes returns count codes shaped XXXXX-XXXXX.
func NewRecoveryCodes(count int) ([]string, error) {
	codes := make([]string, count)
	for i := range codes {
		raw := make([]byte, recoveryHalf*2)
		if _, err := rand.Read(raw); err != nil {
			return nil, fmt.Errorf("recovery code: %w", err)
		}
		var sb strings.Builder
		for j, b := range raw {
			if j == recoveryHalf {
				sb.WriteByte('-')
			}
			sb.WriteByte(recoveryAlphabet[int(b)%len(recoveryAlphabet)])
		}
		codes[i] = sb.String()
	}
	return codes, nil
}

// NormaliseRecovery puts a typed recovery code in the stored shape: upper case,
// no spaces, a dash in the middle.
func NormaliseRecovery(code string) string {
	code = strings.ToUpper(strings.Join(strings.Fields(code), ""))
	if len(code) == recoveryHalf*2 && !strings.Contains(code, "-") {
		code = code[:recoveryHalf] + "-" + code[recoveryHalf:]
	}
	return code
}

// recoveryIterations makes each guess at a stolen recovery-code table cost real time. The salt is the
// account, so one table lookup serves one account's codes and nothing else's.
const recoveryIterations = 210_000

// HashRecovery is what is stored for a recovery code: PBKDF2-HMAC-SHA256 salted with the account, over
// the normalised code. It is deterministic per account, so a typed code is found with one lookup, and it
// needs no key from the vault, so recovery codes still work while the vault is sealed.
func HashRecovery(userID, code string) string {
	key, err := pbkdf2.Key(sha256.New, NormaliseRecovery(code), []byte("studio-mfa-recovery:"+userID), recoveryIterations, 32)
	if err != nil {
		// Only a key length the function refuses can fail it; 32 is fixed.
		panic(err)
	}
	return hex.EncodeToString(key)
}
