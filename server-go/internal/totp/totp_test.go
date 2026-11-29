package totp

import (
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"strings"
	"testing"
	"time"
)

// RFC 6238 appendix B, SHA-1, secret "12345678901234567890", 8 digits there;
// the 6-digit codes are the last six digits of those values.
const rfcSecret = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ" //gitleaks:allow RFC 6238 test vector

func TestCodeMatchesRFC6238Vectors(t *testing.T) {
	cases := map[int64]string{59: "287082", 1111111109: "081804", 1111111111: "050471", 1234567890: "005924", 2000000000: "279037"}
	for unix, want := range cases {
		got, err := Code(rfcSecret, time.Unix(unix, 0))
		if err != nil || got != want {
			t.Fatalf("t=%d: got %q err %v, want %q", unix, got, err, want)
		}
	}
}

func TestCodeRejectsBadSecret(t *testing.T) {
	if _, err := Code("not base32 !!", time.Now()); err == nil {
		t.Fatal("a secret that is not base32 must be refused")
	}
}

func TestVerifyAcceptsCurrentAndNeighbourSteps(t *testing.T) {
	now := time.Unix(1111111109, 0)
	for _, shift := range []int64{-30, 0, 30} {
		code, _ := Code(rfcSecret, now.Add(time.Duration(shift)*time.Second))
		step, ok := Verify(rfcSecret, code, now, 0)
		if !ok || step != (now.Unix()+shift)/30 {
			t.Fatalf("shift %d: step %d ok %v", shift, step, ok)
		}
	}
}

func TestVerifyRejectsOutsideWindowWrongAndMalformed(t *testing.T) {
	now := time.Unix(1111111109, 0)
	far, _ := Code(rfcSecret, now.Add(120*time.Second))
	for _, code := range []string{far, "000000x", "12345", "", " 081804 x"} {
		if _, ok := Verify(rfcSecret, code, now, 0); ok {
			t.Fatalf("%q must not verify", code)
		}
	}
}

func TestVerifyRefusesAStepAlreadyUsed(t *testing.T) {
	now := time.Unix(1111111109, 0)
	code, _ := Code(rfcSecret, now)
	step, ok := Verify(rfcSecret, code, now, 0)
	if !ok {
		t.Fatal("first use must verify")
	}
	if _, ok := Verify(rfcSecret, code, now, step); ok {
		t.Fatal("the same step must not verify twice")
	}
	older, _ := Code(rfcSecret, now.Add(-30*time.Second))
	if _, ok := Verify(rfcSecret, older, now, step); ok {
		t.Fatal("an earlier step than the last used must not verify")
	}
}

func TestVerifyIgnoresSpacesInCode(t *testing.T) {
	now := time.Unix(1111111109, 0)
	if _, ok := Verify(rfcSecret, "081 804", now, 0); !ok {
		t.Fatal("a code typed with a space must verify")
	}
}

func TestNewSecretIsBase32AndRandom(t *testing.T) {
	a, err := NewSecret()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := NewSecret()
	raw, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(a)
	if err != nil || len(raw) != 20 || a == b {
		t.Fatalf("secret %q: decoded %d bytes err %v, equal=%v", a, len(raw), err, a == b)
	}
}

func TestURICarriesIssuerAccountAndSecret(t *testing.T) {
	uri := URI("Excalibase", "a b@x.test", "SECRET")
	for _, part := range []string{"otpauth://totp/Excalibase:a%20b@x.test?", "secret=SECRET", "issuer=Excalibase", "digits=6", "period=30"} {
		if !strings.Contains(uri, part) {
			t.Fatalf("%q missing %q", uri, part)
		}
	}
}

func TestRecoveryCodesAreDistinctAndNormalise(t *testing.T) {
	codes, err := NewRecoveryCodes(10)
	if err != nil || len(codes) != 10 {
		t.Fatalf("got %d codes, err %v", len(codes), err)
	}
	seen := map[string]bool{}
	for _, code := range codes {
		if len(code) != 11 || code[5] != '-' || seen[code] {
			t.Fatalf("bad or repeated code %q", code)
		}
		seen[code] = true
		if NormaliseRecovery(strings.ToLower(code)) != code || NormaliseRecovery(" "+code+" ") != code {
			t.Fatalf("%q does not normalise", code)
		}
	}
}

func TestHashRecoveryIsSlowSaltedPerAccountAndIgnoresTyping(t *testing.T) {
	code := "ABCDE-FGHJK"
	hash := HashRecovery("u1", code)
	if len(hash) != 64 || hash == HashRecovery("u2", code) || hash == HashRecovery("u1", "ABCDE-FGHJM") {
		t.Fatalf("a hash must differ by account and by code: %q", hash)
	}
	if hash != HashRecovery("u1", " abcde-fghjk ") || hash != HashRecovery("u1", "abcdefghjk") {
		t.Fatal("a code typed in lower case, with spaces or without the dash is the same code")
	}
	plain := sha256.Sum256([]byte(code))
	if hash == hex.EncodeToString(plain[:]) {
		t.Fatal("a recovery code must not be stored under plain SHA-256")
	}
	start := time.Now()
	HashRecovery("u1", code)
	if time.Since(start) < time.Millisecond {
		t.Fatal("the hash must cost real time, or a stolen table is quick to crack")
	}
}
